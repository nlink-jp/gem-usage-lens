package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

func rec(id string, ts int64) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{Key: id, Timestamp: time.Unix(ts, 0), Source: model.SourceMain, Model: "gemini-3.7-flash"},
		Cost:        model.Cost{ListPriceUSD: 1},
	}
}

func addRecords(t *testing.T, path string, recs ...model.PricedRecord) {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Upsert(recs); err != nil {
		t.Fatal(err)
	}
}

// execRaw changes the file behind the package's back, as an older build would.
func execRaw(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", fileURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func countIn(n *int) func(Reader) error {
	return func(r Reader) error {
		recs, err := r.Query(Filter{})
		*n = len(recs)
		return err
	}
}

func names(t *testing.T, dir string) string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return fmt.Sprint(out)
}

// Reading leaves the file's bytes and its directory as they were, and works
// where nothing can be written.
func TestView_WritesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.db")
	addRecords(t, path, rec("a", 100), rec("b", 200))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	files := names(t, dir)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	n := 0
	if err := View(context.Background(), path, countIn(&n)); err != nil || n != 2 {
		t.Fatalf("read %d records, %v; want 2", n, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("the store's bytes changed")
	}
	if got := names(t, dir); got != files {
		t.Errorf("directory was %s, is %s", files, got)
	}
}

// What a running writer has committed but not checkpointed lives in the -wal.
func TestView_SeesWhatIsStillInTheWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Upsert([]model.PricedRecord{rec("a", 100)}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("the test needs a filled -wal: %v, %v", fi, err)
	}
	n := 0
	if err := View(context.Background(), path, countIn(&n)); err != nil || n != 1 {
		t.Errorf("read %d records, %v; want the one in the WAL", n, err)
	}
}

// A store that a writer changed while it was read without a lock is read again;
// one that never holds still is an error, not an answer.
func TestView_RereadsAStoreThatChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	addRecords(t, path, rec("a", 100))

	calls, n := 0, 0
	err := View(context.Background(), path, func(r Reader) error {
		calls++
		if err := countIn(&n)(r); err != nil {
			return err
		}
		if calls == 1 {
			addRecords(t, path, rec("b", 200))
		}
		return nil
	})
	if err != nil || calls != 2 || n != 2 {
		t.Errorf("calls=%d records=%d err=%v; want 2 calls and the new record", calls, n, err)
	}

	calls = 0
	err = View(context.Background(), path, func(r Reader) error {
		calls++
		addRecords(t, path, rec(fmt.Sprint("x", calls), int64(300+calls)))
		return nil
	})
	if !errors.Is(err, ErrUnreadable) || calls != viewAttempts {
		t.Errorf("calls=%d err=%v; want ErrUnreadable after %d", calls, err, viewAttempts)
	}
}

// Every query of one View answers from the same moment, even with a writer
// committing between them.
func TestView_OneMomentAcrossQueries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Upsert([]model.PricedRecord{rec("a", 100)}); err != nil {
		t.Fatal(err)
	}
	first, second := 0, 0
	err = View(context.Background(), path, func(r Reader) error {
		if err := countIn(&first)(r); err != nil {
			return err
		}
		if _, err := st.Upsert([]model.PricedRecord{rec("b", 200)}); err != nil {
			return err
		}
		return countIn(&second)(r)
	})
	if err != nil || first != 1 || second != 1 {
		t.Errorf("first=%d second=%d err=%v; want the same moment twice", first, second, err)
	}
}

func TestView_WhatItCannotRead(t *testing.T) {
	ctx := context.Background()
	ok := func(Reader) error { return nil }

	dir := t.TempDir()
	absent := filepath.Join(dir, "sub", "usage.db")
	if err := View(ctx, absent, ok); !errors.Is(err, ErrNoStore) {
		t.Errorf("absent: %v, want ErrNoStore", err)
	}
	if got := names(t, dir); got != "[]" {
		t.Errorf("an absent store was created: %s", got)
	}

	text := filepath.Join(dir, "text.db")
	if err := os.WriteFile(text, []byte("this is not a database, it is a line of text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := View(ctx, text, ok); !errors.Is(err, ErrUnreadable) {
		t.Errorf("not a database: %v, want ErrUnreadable", err)
	}

	old := filepath.Join(dir, "old.db")
	addRecords(t, old, rec("a", 100))
	execRaw(t, old, "ALTER TABLE usage_records DROP COLUMN backend_kind")
	if err := View(ctx, old, ok); !errors.Is(err, ErrOutdated) {
		t.Errorf("old shape: %v, want ErrOutdated", err)
	}
	// Opening it to write is what brings it up to date.
	addRecords(t, old)
	if err := View(ctx, old, ok); err != nil {
		t.Errorf("after an ingest opened it: %v", err)
	}
}

func freshnessOf(t *testing.T, path string) Freshness {
	t.Helper()
	var f Freshness
	if err := View(context.Background(), path, func(r Reader) (err error) { f, err = r.Freshness(); return }); err != nil {
		t.Fatal(err)
	}
	return f
}

// LastIngest is the newest trace of an ingest, whichever build left it.
func TestFreshness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	addRecords(t, path)
	if f := freshnessOf(t, path); f != (Freshness{}) {
		t.Errorf("empty store: %+v, want nothing known", f)
	}

	addRecords(t, path, rec("a", 5000), rec("undated", 0))
	// As an older build leaves it, which does not know the table.
	execRaw(t, path, "UPDATE usage_records SET ingested_at = 6000", "DELETE FROM ingest_runs")
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 6000 || f.NewestRecord.Unix() != 5000 {
		t.Errorf("from the records: %+v", f)
	}
	execRaw(t, path, "INSERT INTO ingest_state (path, updated_at) VALUES ('x', 7000)")
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 7000 {
		t.Errorf("from the offsets: %+v", f)
	}
	execRaw(t, path, "INSERT INTO ingest_runs (id, finished_at, file_errors) VALUES (1, 8000, 3)")
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 8000 || f.FileErrors != 3 {
		t.Errorf("from the finished run: %+v", f)
	}
	// An older build went on ingesting: it leaves no run, so its time counts
	// and the skipped files of the recorded run no longer describe the data.
	execRaw(t, path, "UPDATE ingest_state SET updated_at = 9000")
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 9000 || f.FileErrors != 0 {
		t.Errorf("after an older build: %+v", f)
	}
	// And a store no new build has opened yet has no such table at all.
	execRaw(t, path, "DROP TABLE ingest_runs")
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 9000 {
		t.Errorf("without the table: %+v", f)
	}
}

// SQLite keeps the -wal beside the file a link leads to, not beside the link.
func TestView_ThroughASymlinkSeesTheWAL(t *testing.T) {
	path, link := filepath.Join(t.TempDir(), "usage.db"), filepath.Join(t.TempDir(), "link.db")
	addRecords(t, path, rec("a", 100))
	if err := os.Symlink(path, link); err != nil {
		t.Skip("no symlinks here")
	}
	w, err := Open(link)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.Upsert([]model.PricedRecord{rec("b", 200)}); err != nil {
		t.Fatal(err)
	}
	n := 0
	if err := View(context.Background(), link, countIn(&n)); err != nil || n != 2 {
		t.Fatalf("read %d records, %v; want 2, the last still in the -wal", n, err)
	}
}

// Only a finished run says the store is current. What this build stores before
// that does not, however the run ends: partial, killed, or beside another one.
// An older build's trace does, and a later run must not lose it.
func TestFreshness_OnlyAFinishedRunCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	open := func() Store {
		t.Helper()
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	i := 0
	begin := func(st Store) {
		t.Helper()
		if err := st.BeginIngest(); err != nil {
			t.Fatal(err)
		}
	}
	store := func(st Store) {
		t.Helper()
		i++
		if _, err := st.Upsert([]model.PricedRecord{rec(fmt.Sprint("r", i), 100)}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := open(), open()
	begin(a)
	store(a) // and never ends
	begin(b) // beside it
	store(b)
	if f := freshnessOf(t, path); !f.LastIngest.IsZero() || f.NewestRecord.IsZero() {
		t.Errorf("no run has finished: %+v, want no known ingest", f)
	}
	execRaw(t, path, "UPDATE ingest_runs SET finished_at = 8000, file_errors = 3")
	begin(a)
	store(a)
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 8000 || f.FileErrors != 3 {
		t.Errorf("stored after a finished run: %+v, want what that one left", f)
	}
	execRaw(t, path, "UPDATE ingest_runs SET stored_at = 8500", "UPDATE usage_records SET ingested_at = 9000")
	begin(a)
	store(a)
	if f := freshnessOf(t, path); f.LastIngest.Unix() != 9000 || f.FileErrors != 0 {
		t.Errorf("stored after an older build's run: %+v, want 9000", f)
	}
	if err := a.RecordIngestRun(2); err != nil {
		t.Fatal(err)
	}
	if f := freshnessOf(t, path); time.Since(f.LastIngest) > time.Minute || f.FileErrors != 2 {
		t.Errorf("finished: %+v, want now", f)
	}
}

// A reader that holds a lock while the store is opened is waited for.
func TestOpen_WaitsForALock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	addRecords(t, path, rec("a", 100)) // closed: no -wal, so opening has to switch the mode
	execRaw(t, path, "PRAGMA journal_mode=DELETE")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM usage_records").Scan(&n); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { _ = tx.Rollback() })
	st, err := Open(path)
	if err != nil {
		t.Fatalf("opened while a reader held the lock: %v", err)
	}
	st.Close()
}
