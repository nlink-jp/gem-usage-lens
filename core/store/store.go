// Package store persists priced records durably so reports are fast and the
// accumulated history outlives the source transcripts.
//
// The implementation uses modernc.org/sqlite (pure Go, no CGO) in WAL mode, so
// a running `watch` and an ad-hoc `report` can touch the DB concurrently.
package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/nlink-jp/gem-usage-lens/core/collect"
	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// Store is the persistence boundary. Implementations must be safe to Open
// from a scheduled `ingest` and a long-running `watch` alike.
type Store interface {
	// Upsert idempotently inserts records keyed by Key. It MUST NOT delete
	// existing rows — that is what makes stored data outlive deletion of the
	// source transcripts. Returns the count newly inserted.
	Upsert(recs []model.PricedRecord) (inserted int, err error)

	// Query returns priced records matching the filter, ordered by timestamp.
	Query(f Filter) ([]model.PricedRecord, error)

	// Reprice recomputes cost_usd for every stored record using price, from the
	// token columns already in the store — no source transcript needed. This is
	// what makes a rate-table change apply to history: ingest is incremental,
	// so already-read bytes are never re-priced otherwise. Each record reaches
	// price with its stored timestamp, so it is priced at the rate in force
	// when it was made. dryRun reports what would change without writing.
	Reprice(price func(model.UsageRecord) model.Cost, dryRun bool) (RepriceResult, error)

	// IngestState / SetIngestState track how far each source file has been
	// read, so ingest only consumes bytes appended since last time, and the
	// parse state that must outlive a pass (the first resume's offset;
	// ADR-0002 design §2.4). A state stored before that column existed reads
	// as Known false.
	IngestState(path string) (offset int64, ok bool, ps collect.ParseState, err error)
	SetIngestState(path string, size, mtime, offset int64, ps collect.ParseState) error

	// RecordIngestRun notes that an ingest of every root finished now, having
	// skipped fileErrors unreadable files. It is written even when nothing was
	// new: that is what tells "nothing was used" from "nothing was ingested".
	RecordIngestRun(fileErrors int) error

	// BeginIngest goes before anything an ingest stores. Every write from then on
	// is marked as this build's and is no sign that the store is current; only
	// RecordIngestRun says that. What an older build ingested, which leaves no
	// other trace, is taken over first.
	BeginIngest() error

	// FillProject names the project of the rows from one transcript — the
	// keys keyBase@<offset> — that were stored without one, and returns how
	// many it named. A row that has a project is never changed. It writes only
	// when there is a row to name, so calling it on every pass is cheap
	// (docs/en/intake-usage-design.md §3.2).
	FillProject(keyBase, project string) (int64, error)

	Close() error
}

// RepriceResult summarizes a Reprice pass.
type RepriceResult struct {
	Scanned     int     // rows examined
	Changed     int     // rows whose cost differed (written unless dryRun)
	OldTotalUSD float64 // sum of cost_usd before
	NewTotalUSD float64 // sum of cost_usd after
}

// Filter constrains a Query. Zero values mean "unbounded".
type Filter struct {
	Since  int64        // unix seconds; 0 = no lower bound
	Until  int64        // unix seconds; 0 = no upper bound
	Source model.Source // "" = every call source
}

const schema = `
CREATE TABLE IF NOT EXISTS usage_records (
  record_key      TEXT PRIMARY KEY,
  ts              INTEGER,
  host            TEXT,
  session_id      TEXT,
  project         TEXT,
  model           TEXT,
  source          TEXT,
  location        TEXT,
  prompt_tokens   INTEGER,
  output_tokens   INTEGER,
  thoughts_tokens INTEGER,
  cached_tokens   INTEGER,
  total_tokens    INTEGER,
  checksum_ok     INTEGER,
  partial         INTEGER,
  cost_usd        REAL,
  ingested_at     INTEGER
);
CREATE INDEX IF NOT EXISTS idx_usage_ts      ON usage_records(ts);
CREATE INDEX IF NOT EXISTS idx_usage_source  ON usage_records(source);
CREATE INDEX IF NOT EXISTS idx_usage_model   ON usage_records(model);
CREATE INDEX IF NOT EXISTS idx_usage_session ON usage_records(session_id);

CREATE TABLE IF NOT EXISTS ingest_state (
  path        TEXT PRIMARY KEY,
  size        INTEGER,
  mtime       INTEGER,
  last_offset INTEGER,
  updated_at  INTEGER
);

-- One row. finished_at and file_errors: the last ingest that read every root
-- and finished, or what BeginIngest took over; 0 when there is none. stored_at:
-- when a build that keeps this table last stored anything.
CREATE TABLE IF NOT EXISTS ingest_runs (
  id          INTEGER PRIMARY KEY CHECK (id = 1),
  finished_at INTEGER NOT NULL,
  file_errors INTEGER NOT NULL,
  stored_at   INTEGER NOT NULL DEFAULT 0
);
`

type sqliteStore struct {
	db *sql.DB
}

// Store file permissions. The DB holds metadata (project paths, timestamps)
// that is personal, so it is kept owner-only: the data dir is 0700 (which also
// shields the WAL/SHM sidecars) and the DB file is 0600.
const (
	dirPerms    os.FileMode = 0o700
	dbFilePerms os.FileMode = 0o600
)

// Open opens (creating if absent) the SQLite store at path, enabling WAL
// mode and creating the schema.
func Open(path string) (Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, dirPerms); err != nil {
			return nil, err
		}
		_ = os.Chmod(dir, dirPerms) // tighten a pre-existing dir too; best-effort
	}
	db, err := sql.Open("sqlite", fileURI(path))
	if err != nil {
		return nil, err
	}
	for _, pragma := range []string{
		"PRAGMA busy_timeout=5000", // first: the next one already needs a lock
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		_ = os.Chmod(path, dbFilePerms)
	}
	return &sqliteStore{db: db}, nil
}

// addedColumns are columns introduced after the first release, per table.
// `CREATE TABLE IF NOT EXISTS` leaves an existing table untouched, so a new
// column must also be listed here (idempotent `ALTER TABLE`, run on every
// Open). Reads of a migrated column need COALESCE, since old rows are NULL. A
// migration cannot backfill from the transcripts: ingest is incremental and
// the bytes are already consumed.
var addedColumns = []struct{ table, name, decl string }{
	// v0.1.1: tool-use prompt tokens (the API bucket gem-agent does not write;
	// derived from the checksum remainder). Old rows read as NULL → 0 and are
	// re-derived on read, so `reprice` prices them without a rebuild.
	{"usage_records", "tool_prompt_tokens", "INTEGER"},
	// ADR-0002: which runtime and profile a call ran on, the kind as resolved
	// at ingest, and whether its region was assumed. Old rows are gem-agent's
	// and read as gem-agent / "" / vertex / 0.
	{"usage_records", "runtime", "TEXT"},
	{"usage_records", "backend", "TEXT"},
	{"usage_records", "backend_kind", "TEXT"},
	{"usage_records", "location_assumed", "INTEGER"},
	// ADR-0002 design §2.2: the first resume's offset; NULL = not known yet.
	{"ingest_state", "first_resumed", "INTEGER"},
}

func migrate(db *sql.DB) error {
	existing := map[string]map[string]bool{}
	for _, c := range addedColumns {
		cols, ok := existing[c.table]
		if !ok {
			var err error
			if cols, err = tableColumns(db, c.table); err != nil {
				return err
			}
			existing[c.table] = cols
		}
		if cols[c.name] {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.name + " " + c.decl); err != nil {
			return fmt.Errorf("add column %s.%s: %w", c.table, c.name, err)
		}
		cols[c.name] = true
	}
	return nil
}

// queryer is the read side a *sql.DB and a *sql.Tx share.
type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// tableColumns returns the column names of a table, none when it does not
// exist. table is one of this package's own names, never input.
func tableColumns(db queryer, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid         int
			name, ctype string
			notNull, pk int
			dflt        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

const upsertSQL = `INSERT INTO usage_records
 (record_key, ts, host, session_id, project, model, source, location,
  prompt_tokens, output_tokens, thoughts_tokens, cached_tokens, total_tokens, tool_prompt_tokens,
  checksum_ok, partial, cost_usd, ingested_at,
  runtime, backend, backend_kind, location_assumed)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(record_key) DO NOTHING`

func (s *sqliteStore) Upsert(recs []model.PricedRecord) (int, error) {
	if len(recs) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(upsertSQL)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	defer stmt.Close()

	now := time.Now().Unix()
	inserted := 0
	for _, r := range recs {
		if r.Key == "" {
			tx.Rollback()
			return inserted, fmt.Errorf("record without a key (session %s)", r.SessionID)
		}
		var tsUnix int64
		if !r.Timestamp.IsZero() {
			tsUnix = r.Timestamp.Unix()
		}
		res, err := stmt.Exec(
			r.Key, tsUnix, r.Host, r.SessionID, r.Project, r.Model, string(r.Source), r.Location,
			r.Usage.Prompt, r.Usage.Output, r.Usage.Thoughts, r.Usage.Cached, r.Usage.Total, r.Usage.ToolPrompt,
			boolInt(r.Usage.ChecksumOK()), boolInt(r.Partial), r.Cost.ListPriceUSD, now,
			runtimeOrDefault(r.Runtime), r.Backend, kindOrDefault(r.BackendKind), boolInt(r.LocationAssumed),
		)
		if err != nil {
			tx.Rollback()
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	if _, err := tx.Exec(markStored, now); err != nil {
		tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	return inserted, nil
}

// runtimeOrDefault and kindOrDefault store what an unset field means — the
// same values the COALESCE in the reads gives a row written before ADR-0002.
func runtimeOrDefault(r string) string {
	if r == "" {
		return model.RuntimeGemAgent
	}
	return r
}

func kindOrDefault(k string) string {
	if k == "" {
		return model.KindVertex
	}
	return k
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const querySelect = `SELECT record_key, ts, host, session_id, project, model, source, location,
 prompt_tokens, output_tokens, thoughts_tokens, cached_tokens, total_tokens, COALESCE(tool_prompt_tokens, 0), partial, cost_usd,
 COALESCE(runtime, 'gem-agent'), COALESCE(backend, ''), COALESCE(backend_kind, 'vertex'), COALESCE(location_assumed, 0)
 FROM usage_records WHERE 1=1`

func (s *sqliteStore) Query(f Filter) ([]model.PricedRecord, error) {
	return queryRecords(s.db, f)
}

func queryRecords(db queryer, f Filter) ([]model.PricedRecord, error) {
	q := querySelect
	var args []any
	if f.Since > 0 {
		q += " AND ts >= ?"
		args = append(args, f.Since)
	}
	if f.Until > 0 {
		q += " AND ts <= ?"
		args = append(args, f.Until)
	}
	if f.Source != "" {
		q += " AND source = ?"
		args = append(args, string(f.Source))
	}
	q += " ORDER BY ts, record_key"

	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.PricedRecord
	for rows.Next() {
		var r model.PricedRecord
		var tsUnix int64
		var src string
		var partial, assumed int
		if err := rows.Scan(
			&r.Key, &tsUnix, &r.Host, &r.SessionID, &r.Project, &r.Model, &src, &r.Location,
			&r.Usage.Prompt, &r.Usage.Output, &r.Usage.Thoughts, &r.Usage.Cached, &r.Usage.Total, &r.Usage.ToolPrompt,
			&partial, &r.Cost.ListPriceUSD,
			&r.Runtime, &r.Backend, &r.BackendKind, &assumed,
		); err != nil {
			return out, err
		}
		r.LocationAssumed = assumed != 0
		r.Source = model.Source(src)
		r.Partial = partial != 0
		// Rows written before the tool-prompt column existed carry the bucket
		// inside total only; derive it on read so old stores report correctly.
		r.Usage = r.Usage.WithDerivedToolPrompt()
		if tsUnix > 0 {
			r.Timestamp = time.Unix(tsUnix, 0).UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const repriceSelect = `SELECT record_key, COALESCE(ts, 0), model, source, location,
 prompt_tokens, output_tokens, thoughts_tokens, cached_tokens, total_tokens, COALESCE(tool_prompt_tokens, 0), cost_usd,
 COALESCE(runtime, 'gem-agent'), COALESCE(backend, ''), COALESCE(backend_kind, 'vertex'), COALESCE(location_assumed, 0)
 FROM usage_records`

func (s *sqliteStore) Reprice(price func(model.UsageRecord) model.Cost, dryRun bool) (RepriceResult, error) {
	var res RepriceResult

	// Collect first, then write: SQLite dislikes UPDATEs issued while its own
	// SELECT cursor is still open on the same table.
	type change struct {
		key        string
		cost       float64
		toolPrompt int64
		checksumOK bool
	}
	var changes []change

	rows, err := s.db.Query(repriceSelect)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var rec model.UsageRecord
		var src string
		var old float64
		var ts int64
		var assumed int
		if err := rows.Scan(
			&rec.Key, &ts, &rec.Model, &src, &rec.Location,
			&rec.Usage.Prompt, &rec.Usage.Output, &rec.Usage.Thoughts, &rec.Usage.Cached, &rec.Usage.Total, &rec.Usage.ToolPrompt, &old,
			&rec.Runtime, &rec.Backend, &rec.BackendKind, &assumed,
		); err != nil {
			rows.Close()
			return res, err
		}
		// The kind and region decided at ingest are the ones repriced: a
		// non-Vertex row stays at 0, an assumed region stays assumed.
		rec.LocationAssumed = assumed != 0
		rec.Source = model.Source(src)
		// The record is priced at its own time (ADR-0001), so repricing is
		// deterministic and a later price period never reaches back into
		// earlier history. ts 0 (no timestamp) stays zero → first period.
		if ts != 0 {
			rec.Timestamp = time.Unix(ts, 0)
		}
		rec.Usage = rec.Usage.WithDerivedToolPrompt()
		now := price(rec).ListPriceUSD

		res.Scanned++
		res.OldTotalUSD += old
		res.NewTotalUSD += now
		if now != old {
			res.Changed++
			changes = append(changes, change{rec.Key, now, rec.Usage.ToolPrompt, rec.Usage.ChecksumOK()})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	if dryRun || len(changes) == 0 {
		return res, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return res, err
	}
	// Reprice also persists the derived tool-prompt bucket and the checksum
	// verdict it restores, so a store migrated from v0.1.0 stops reporting
	// those rows as mismatches once repriced.
	stmt, err := tx.Prepare("UPDATE usage_records SET cost_usd = ?, tool_prompt_tokens = ?, checksum_ok = ? WHERE record_key = ?")
	if err != nil {
		tx.Rollback()
		return res, err
	}
	defer stmt.Close()
	for _, c := range changes {
		if _, err := stmt.Exec(c.cost, c.toolPrompt, boolInt(c.checksumOK), c.key); err != nil {
			tx.Rollback()
			return res, err
		}
	}
	return res, tx.Commit()
}

func (s *sqliteStore) IngestState(path string) (int64, bool, collect.ParseState, error) {
	var off int64
	var first sql.NullInt64
	err := s.db.QueryRow("SELECT last_offset, first_resumed FROM ingest_state WHERE path = ?", path).Scan(&off, &first)
	if err == sql.ErrNoRows {
		return 0, false, collect.ParseState{}, nil
	}
	if err != nil {
		return 0, false, collect.ParseState{}, err
	}
	return off, true, collect.ParseState{FirstResumed: first.Int64, Known: first.Valid}, nil
}

func (s *sqliteStore) SetIngestState(path string, size, mtime, offset int64, ps collect.ParseState) error {
	var first sql.NullInt64
	if ps.Known {
		first = sql.NullInt64{Int64: ps.FirstResumed, Valid: true}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.Exec(markStored, now); err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO ingest_state (path, size, mtime, last_offset, updated_at, first_resumed)
		 VALUES (?,?,?,?,?,?)
		 ON CONFLICT(path) DO UPDATE SET
		   size=excluded.size, mtime=excluded.mtime,
		   last_offset=excluded.last_offset, updated_at=excluded.updated_at,
		   first_resumed=excluded.first_resumed`,
		path, size, mtime, offset, now, first,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *sqliteStore) RecordIngestRun(fileErrors int) error {
	_, err := s.db.Exec(
		`INSERT INTO ingest_runs (id, finished_at, file_errors) VALUES (1,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   finished_at=excluded.finished_at, file_errors=excluded.file_errors`,
		time.Now().Unix(), fileErrors,
	)
	return err
}

// markStored goes into the transaction of every write whose time queryFreshness
// would otherwise take for an ingest at work. An ingest that is killed, fails or
// runs beside another one is therefore marked as far as it got.
const markStored = `INSERT INTO ingest_runs (id, finished_at, file_errors, stored_at) VALUES (1,0,0,?)
	 ON CONFLICT(id) DO UPDATE SET stored_at=max(stored_at, excluded.stored_at)`

func (s *sqliteStore) BeginIngest() error {
	f, err := queryFreshness(s.db)
	if err != nil || f.LastIngest.IsZero() {
		return err
	}
	// A complete run may have ended meanwhile; the later of the two stands.
	_, err = s.db.Exec(
		`INSERT INTO ingest_runs (id, finished_at, file_errors) VALUES (1,?,?)
		 ON CONFLICT(id) DO UPDATE SET finished_at=excluded.finished_at, file_errors=excluded.file_errors
		 WHERE excluded.finished_at > finished_at`,
		f.LastIngest.Unix(), f.FileErrors,
	)
	return err
}

// fillProjectWhere selects one transcript's rows without a project. Keys are
// keyBase + "@" + decimal offset, so the range [keyBase@, keyBase A) holds them
// ('A' follows '@') and uses the primary key; the GLOB keeps out another file
// whose name merely starts with keyBase@.
const fillProjectWhere = ` WHERE record_key >= ?1 AND record_key < ?2
 AND substr(record_key, length(?1) + 1) <> ''
 AND substr(record_key, length(?1) + 1) NOT GLOB '*[^0-9]*'
 AND (project IS NULL OR project = '')`

func (s *sqliteStore) FillProject(keyBase, project string) (int64, error) {
	if keyBase == "" || project == "" {
		return 0, nil
	}
	lo, hi := keyBase+"@", keyBase+"A"
	var any int
	if err := s.db.QueryRow("SELECT EXISTS (SELECT 1 FROM usage_records"+fillProjectWhere+")", lo, hi).Scan(&any); err != nil {
		return 0, err
	}
	if any == 0 {
		return 0, nil
	}
	res, err := s.db.Exec("UPDATE usage_records SET project = ?3"+fillProjectWhere, lo, hi, project)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountGemAgentRowsBySessionReadOnly counts the rows stored as gem-agent's
// whose session ID is one of ids — nagent's transcript names. Session IDs are
// UUIDs, so a match means nagent records were ingested as gem-agent's by a
// build that read one root at a time (ADR-0002 decision 3, as revised).
//
// It is a diagnosis, so it neither migrates nor writes the user's store
// (design §5 item 3): the store is opened read-only, and a store from before
// ADR-0002, which has no runtime column, counts every row as gem-agent's.
func CountGemAgentRowsBySessionReadOnly(path string, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	path, err := followLink(path)
	if err != nil {
		return 0, err
	}
	st, err := stateOf(path)
	if err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", readOnlyURI(path, st.wal))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	cols, err := tableColumns(db, "usage_records")
	if err != nil {
		return 0, err
	}
	cond := "COALESCE(runtime, 'gem-agent') = 'gem-agent'"
	if !cols["runtime"] {
		cond = "1 = 1"
	}
	return countBySession(db, cond, ids)
}

// fileURI hands the driver path as a file: URI with the path escaped. The
// driver takes a DSN, so a bare path with "?" or "#" in it would be cut there
// and the store would be created somewhere else.
func fileURI(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return slashedURI(filepath.ToSlash(path))
}

// slashedURI builds the URI of an absolute path with forward slashes. A
// Windows path ("C:/…") gets the leading slash a URI path needs: without it
// the drive would be read as the URI's host.
func slashedURI(slashed string) string {
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

// readOnlyURI opens path without writing anything beside it. A read-only
// connection to a WAL database still creates the -shm and -wal files when they
// are absent, so with no -wal — no writer, nothing uncheckpointed to miss —
// the file is opened immutable, which needs neither. With a -wal present the
// sidecars already exist and mode=ro creates nothing new. immutable takes no
// lock either, which is why View looks again afterwards.
func readOnlyURI(path string, wal bool) string {
	u := fileURI(path) + "?mode=ro&_pragma=busy_timeout(5000)"
	if !wal {
		u += "&immutable=1"
	}
	return u
}

// sessionChunk keeps an IN list under SQLite's limit on bound variables.
const sessionChunk = 500

func countBySession(db *sql.DB, cond string, ids []string) (int, error) {
	total := 0
	for len(ids) > 0 {
		n := len(ids)
		if n > sessionChunk {
			n = sessionChunk
		}
		chunk := ids[:n]
		ids = ids[n:]
		args := make([]any, len(chunk))
		marks := make([]string, len(chunk))
		for i, id := range chunk {
			args[i] = id
			marks[i] = "?"
		}
		var c int
		q := "SELECT COUNT(*) FROM usage_records WHERE " + cond + " AND session_id IN (" + strings.Join(marks, ",") + ")"
		if err := db.QueryRow(q, args...).Scan(&c); err != nil {
			return total, err
		}
		total += c
	}
	return total, nil
}

func (s *sqliteStore) Close() error { return s.db.Close() }
