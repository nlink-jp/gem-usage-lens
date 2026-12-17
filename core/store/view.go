package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// What View answers when there is nothing to read from.
var (
	ErrNoStore    = errors.New("no store")            // the file is not there
	ErrOutdated   = errors.New("store is outdated")   // written by an older build and not migrated yet
	ErrUnreadable = errors.New("store is unreadable") // it cannot be opened or read, or keeps changing
)

// Reader is the store as View opens it: read-only, every answer from the same
// moment.
type Reader interface {
	Query(f Filter) ([]model.PricedRecord, error)
	Freshness() (Freshness, error)
}

// Freshness is how recent the stored data is.
type Freshness struct {
	// LastIngest is when an ingest last read every root and finished. A build
	// without ingest_runs leaves only the times of the files and records it
	// stored, and only when there was something new; those count as well. What a
	// newer build stored in a run that did not finish, or did not read every
	// root, does not. Zero when there is nothing to go by.
	LastIngest time.Time
	// FileErrors is how many files that run skipped because they could not be
	// read; 0 when the last ingest left no count.
	FileErrors int
	// NewestRecord is the time of the newest usage record, zero when none.
	NewestRecord time.Time
}

// requiredColumns is what a Reader reads. A store that lacks one was last
// opened by an older build; opening it to ingest adds them. ingest_runs is not
// here: Freshness does without it.
var requiredColumns = map[string][]string{
	"usage_records": {"record_key", "ts", "tool_prompt_tokens", "cost_usd", "ingested_at",
		"runtime", "backend", "backend_kind", "location_assumed"},
	"ingest_state": {"updated_at"},
}

// viewAttempts bounds the rereads of a store that changes under View.
const viewAttempts = 3

// View calls fn with the store at path, opened to read and nothing else: the
// store is not changed, and it may lie where this process cannot write. fn sees one moment of the store. It may be called again when the store
// changed while it was read without a lock; what an earlier call produced must
// then be dropped.
func View(ctx context.Context, path string, fn func(Reader) error) error {
	path, err := followLink(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w at %s", ErrNoStore, path)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	var last error
	for range viewAttempts {
		before, err := stateOf(path)
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w at %s", ErrNoStore, path)
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		err = viewOnce(ctx, path, before, fn)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if before.wal && !errors.Is(err, ErrUnreadable) {
			return err // read under SQLite's own locks: whatever it says holds
		}
		if after, serr := stateOf(path); serr == nil && before.same(after) {
			return err
		}
		last = err
	}
	if last != nil {
		return fmt.Errorf("%w: it kept changing while it was read (%v)", ErrUnreadable, last)
	}
	return fmt.Errorf("%w: it kept changing while it was read", ErrUnreadable)
}

// followLink returns the file path leads to. SQLite keeps the -wal beside that
// file, so looking beside a link would miss it, and the latest records with it.
// On Windows SQLite takes the link's own name.
func followLink(path string) (string, error) {
	if runtime.GOOS == "windows" {
		return path, nil
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path, err
	}
	return real, nil
}

// fileState is what tells two moments of a store file apart.
type fileState struct {
	info os.FileInfo
	wal  bool
}

func stateOf(path string) (fileState, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return fileState{}, err
	}
	_, werr := os.Stat(path + "-wal")
	return fileState{info: fi, wal: werr == nil}, nil
}

func (a fileState) same(b fileState) bool {
	return a.wal == b.wal && a.info.Size() == b.info.Size() &&
		a.info.ModTime().Equal(b.info.ModTime()) && os.SameFile(a.info, b.info)
}

func viewOnce(ctx context.Context, path string, st fileState, fn func(Reader) error) error {
	unreadable := func(err error) error { return fmt.Errorf("%w: %v", ErrUnreadable, err) }
	db, err := sql.Open("sqlite", readOnlyURI(path, st.wal))
	if err != nil {
		return unreadable(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil) // one transaction: every query sees the same moment
	if err != nil {
		return unreadable(err)
	}
	defer tx.Rollback()
	for table, cols := range requiredColumns {
		have, err := tableColumns(tx, table)
		if err != nil {
			return unreadable(err)
		}
		for _, c := range cols {
			if !have[c] {
				return fmt.Errorf("%w: %s.%s is missing", ErrOutdated, table, c)
			}
		}
	}
	return fn(&txReader{tx})
}

// txReader reads inside View's transaction. Every failure is ErrUnreadable.
type txReader struct{ tx *sql.Tx }

func wrapRead[T any](v T, err error) (T, error) {
	if err != nil {
		return v, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	return v, nil
}

func (r *txReader) Query(f Filter) ([]model.PricedRecord, error) {
	return wrapRead(queryRecords(r.tx, f))
}

func (r *txReader) Freshness() (Freshness, error) {
	return wrapRead(queryFreshness(r.tx))
}

func queryFreshness(q queryer) (Freshness, error) {
	var f Freshness
	var newest, stored, offsets sql.NullInt64
	if err := q.QueryRow("SELECT MAX(ts), MAX(ingested_at) FROM usage_records").Scan(&newest, &stored); err != nil {
		return f, err
	}
	if err := q.QueryRow("SELECT MAX(updated_at) FROM ingest_state").Scan(&offsets); err != nil {
		return f, err
	}
	last := max(stored.Int64, offsets.Int64)

	cols, err := tableColumns(q, "ingest_runs")
	if err != nil {
		return f, err
	}
	if len(cols) > 0 {
		var at, marked int64
		var fileErrors int
		err := q.QueryRow("SELECT finished_at, file_errors, stored_at FROM ingest_runs WHERE id = 1").Scan(&at, &fileErrors, &marked)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return f, err
		}
		if last <= marked {
			last = 0 // this build's own writes: only a finished run counts, and at holds it
		}
		// A later trace belongs to another run, whose skipped files are unknown.
		if err == nil && at >= last {
			last, f.FileErrors = at, fileErrors
		}
	}
	if last > 0 {
		f.LastIngest = time.Unix(last, 0).UTC()
	}
	if newest.Int64 > 0 {
		f.NewestRecord = time.Unix(newest.Int64, 0).UTC()
	}
	return f, nil
}
