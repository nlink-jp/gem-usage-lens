package store

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/collect"
	"github.com/nlink-jp/gem-usage-lens/core/model"
)

func openTemp(t *testing.T) (Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "data", "usage.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, p
}

func priced(key string, ts time.Time, src model.Source, u model.Usage, cost float64, partial bool) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{Key: key, Timestamp: ts, Host: "h", SessionID: "s1", Project: "/p", Model: "gemini-3.7-flash", Source: src, Location: "global", Partial: partial, Usage: u},
		Cost:        model.Cost{ListPriceUSD: cost},
	}
}

func TestUpsertIsIdempotentAndQueryRoundTrips(t *testing.T) {
	st, _ := openTemp(t)
	ts := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	recs := []model.PricedRecord{
		priced("a.jsonl@10", ts, model.SourceMain, model.Usage{Prompt: 100, Output: 10, Thoughts: 5, Cached: 60, Total: 115}, 1.25, false),
		priced("a.jsonl@200", ts.Add(time.Hour), model.SourceRisk, model.Usage{Prompt: 50, Output: 5, Total: 55}, 0.5, true),
	}
	n, err := st.Upsert(recs)
	if err != nil || n != 2 {
		t.Fatalf("first upsert: %d %v", n, err)
	}
	n, err = st.Upsert(recs)
	if err != nil || n != 0 {
		t.Fatalf("re-upsert must insert nothing: %d %v", n, err)
	}

	got, err := st.Query(Filter{})
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %d", err, len(got))
	}
	r := got[0]
	if r.Key != "a.jsonl@10" || r.Source != model.SourceMain || r.Location != "global" || r.Partial || r.Cost.ListPriceUSD != 1.25 {
		t.Fatalf("round trip: %+v", r)
	}
	if r.Usage != (model.Usage{Prompt: 100, Output: 10, Thoughts: 5, Cached: 60, Total: 115}) {
		t.Fatalf("usage: %+v", r.Usage)
	}
	if !r.Timestamp.Equal(ts) {
		t.Fatalf("timestamp: %v", r.Timestamp)
	}
	if !got[1].Partial {
		t.Fatal("partial flag lost")
	}

	// Filters: time range and source.
	if got, _ = st.Query(Filter{Since: ts.Add(30 * time.Minute).Unix()}); len(got) != 1 || got[0].Key != "a.jsonl@200" {
		t.Fatalf("since filter: %+v", got)
	}
	if got, _ = st.Query(Filter{Until: ts.Add(30 * time.Minute).Unix()}); len(got) != 1 || got[0].Key != "a.jsonl@10" {
		t.Fatalf("until filter: %+v", got)
	}
	if got, _ = st.Query(Filter{Source: model.SourceRisk}); len(got) != 1 {
		t.Fatalf("source filter: %+v", got)
	}
}

func TestUpsertRejectsEmptyKey(t *testing.T) {
	st, _ := openTemp(t)
	if _, err := st.Upsert([]model.PricedRecord{priced("", time.Now(), model.SourceMain, model.Usage{}, 0, false)}); err == nil {
		t.Fatal("an empty key would collapse every keyless record onto one row")
	}
}

func TestRepriceRewritesFromTokenColumns(t *testing.T) {
	st, _ := openTemp(t)
	ts := time.Now()
	st.Upsert([]model.PricedRecord{
		priced("k1", ts, model.SourceMain, model.Usage{Prompt: 1_000_000, Total: 1_000_000}, 0, false), // stored at $0 (unpriced at the time)
		priced("k2", ts, model.SourceWebSearch, model.Usage{Prompt: 10, Total: 10}, 0.5, false),
	})
	price := func(r model.UsageRecord) model.Cost {
		if r.Source == model.SourceWebSearch {
			return model.Cost{ListPriceUSD: 0.5} // unchanged
		}
		return model.Cost{ListPriceUSD: float64(r.Usage.Prompt) / 1e6 * 0.75}
	}
	dry, err := st.Reprice(price, true)
	if err != nil || dry.Scanned != 2 || dry.Changed != 1 || dry.OldTotalUSD != 0.5 || dry.NewTotalUSD != 1.25 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	got, _ := st.Query(Filter{})
	if got[0].Cost.ListPriceUSD != 0 && got[1].Cost.ListPriceUSD != 0 {
		t.Fatal("dry run must not write")
	}
	res, err := st.Reprice(price, false)
	if err != nil || res.Changed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	got, _ = st.Query(Filter{})
	sum := got[0].Cost.ListPriceUSD + got[1].Cost.ListPriceUSD
	if sum != 1.25 {
		t.Fatalf("after reprice: %v", sum)
	}
}

func TestIngestState(t *testing.T) {
	st, _ := openTemp(t)
	if off, ok, ps, err := st.IngestState("/x"); err != nil || ok || off != 0 || ps.Known {
		t.Fatalf("unknown path: %d %v %+v %v", off, ok, ps, err)
	}
	if err := st.SetIngestState("/x", 100, 1, 100, collect.ParseState{}); err != nil {
		t.Fatal(err)
	}
	if off, ok, ps, _ := st.IngestState("/x"); !ok || off != 100 || ps.Known {
		t.Fatalf("an unknown state is stored as unknown: %d %v %+v", off, ok, ps)
	}
	for _, want := range []collect.ParseState{collect.NoResume, {FirstResumed: 4096, Known: true}} {
		if err := st.SetIngestState("/x", 250, 2, 250, want); err != nil {
			t.Fatal(err)
		}
		if off, ok, ps, _ := st.IngestState("/x"); !ok || off != 250 || ps != want {
			t.Fatalf("%d %v %+v, want %+v", off, ok, ps, want)
		}
	}
}

func TestOpenTightensPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix modes only")
	}
	_, p := openTemp(t)
	if fi, _ := os.Stat(filepath.Dir(p)); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir perms %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("db perms %v", fi.Mode().Perm())
	}
}

// A store created by v0.1.0 has no tool_prompt_tokens column and holds rows
// whose total exceeds the written buckets. Open must add the column, Query
// must derive the bucket on read, and Reprice must persist it.
func TestMigrationFromV010DerivesToolPrompt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "usage.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE TABLE usage_records (record_key TEXT PRIMARY KEY, ts INTEGER, host TEXT, session_id TEXT,
	 project TEXT, model TEXT, source TEXT, location TEXT, prompt_tokens INTEGER, output_tokens INTEGER,
	 thoughts_tokens INTEGER, cached_tokens INTEGER, total_tokens INTEGER, checksum_ok INTEGER, partial INTEGER,
	 cost_usd REAL, ingested_at INTEGER);
	 INSERT INTO usage_records VALUES ('k', 1, 'h', 's', '/p', 'gemini-3.7-flash', 'web_fetch', 'global',
	 1200, 900, 40, 0, 9140, 0, 0, 0.5, 1);`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	got, err := st.Query(Filter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %d", err, len(got))
	}
	if got[0].Usage.ToolPrompt != 7000 || !got[0].Usage.ChecksumOK() {
		t.Fatalf("derived on read: %+v", got[0].Usage)
	}
	res, err := st.Reprice(func(r model.UsageRecord) model.Cost {
		return model.Cost{ListPriceUSD: float64(r.Usage.ToolPrompt) / 1e6}
	}, false)
	if err != nil || res.Changed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	var tool int64
	var ok int
	db, _ = sql.Open("sqlite", p)
	defer db.Close()
	if err := db.QueryRow("SELECT tool_prompt_tokens, checksum_ok FROM usage_records WHERE record_key='k'").Scan(&tool, &ok); err != nil {
		t.Fatal(err)
	}
	if tool != 7000 || ok != 1 {
		t.Fatalf("reprice must persist the derived bucket and the checksum verdict: %d %d", tool, ok)
	}
}

func TestReopenKeepsRows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "usage.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	st.Upsert([]model.PricedRecord{priced("k", time.Now(), model.SourceMain, model.Usage{Prompt: 1, Total: 1}, 0.1, false)})
	st.Close()
	st2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if got, _ := st2.Query(Filter{}); len(got) != 1 {
		t.Fatal("rows must survive reopen (schema is IF NOT EXISTS)")
	}
}

// A store written before ADR-0002 has none of its columns. Open adds them;
// the rows it already held read as gem-agent / "" / vertex / not assumed, and
// their keys, costs and locations do not change. The ingest state stored then
// reads as not known yet (design §2.4).
func TestMigrationFromBeforeADR0002(t *testing.T) {
	p := filepath.Join(t.TempDir(), "usage.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE TABLE usage_records (record_key TEXT PRIMARY KEY, ts INTEGER, host TEXT, session_id TEXT,
	 project TEXT, model TEXT, source TEXT, location TEXT, prompt_tokens INTEGER, output_tokens INTEGER,
	 thoughts_tokens INTEGER, cached_tokens INTEGER, total_tokens INTEGER, checksum_ok INTEGER, partial INTEGER,
	 cost_usd REAL, ingested_at INTEGER, tool_prompt_tokens INTEGER);
	 CREATE TABLE ingest_state (path TEXT PRIMARY KEY, size INTEGER, mtime INTEGER, last_offset INTEGER, updated_at INTEGER);
	 INSERT INTO usage_records VALUES ('projects/x/a.jsonl@120', 1764400000, 'h', 'a', '/p', 'gemini-4-neon', 'main', 'us-central1',
	 1000, 100, 10, 0, 1110, 1, 0, 0.0123, 1, 0);
	 INSERT INTO ingest_state VALUES ('/s/projects/x/a.jsonl', 900, 1, 900, 1);`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	got, err := st.Query(Filter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %d", err, len(got))
	}
	r := got[0]
	if r.Runtime != "gem-agent" || r.Backend != "" || r.BackendKind != "vertex" || r.LocationAssumed {
		t.Fatalf("an old row reads as gem-agent's: %+v", r.UsageRecord)
	}
	if r.Key != "projects/x/a.jsonl@120" || r.Cost.ListPriceUSD != 0.0123 || r.Location != "us-central1" {
		t.Fatalf("an old row keeps its key, cost and location: %+v", r)
	}
	off, ok, ps, err := st.IngestState("/s/projects/x/a.jsonl")
	if err != nil || !ok || off != 900 || ps.Known {
		t.Fatalf("old ingest state: %d %v %+v %v", off, ok, ps, err)
	}
	// Reopening runs the migration again without effect.
	st.Close()
	if st, err = Open(p); err != nil {
		t.Fatalf("a second Open must be idempotent: %v", err)
	}
}

func TestNewColumnsRoundTrip(t *testing.T) {
	st, _ := openTemp(t)
	rec := priced("nagent:projects/x/b.jsonl@10", time.Unix(1764400000, 0), model.SourceRisk, model.Usage{Prompt: 10, Output: 1, Total: 11}, 0.5, false)
	rec.Runtime, rec.Backend, rec.BackendKind, rec.LocationAssumed, rec.Location = "nagent", "gemini-eu", "vertex", true, ""
	local := priced("nagent:projects/x/b.jsonl@90", time.Unix(1764400001, 0), model.SourceMain, model.Usage{Prompt: 10, Output: 1, Total: 11}, 0, false)
	local.Runtime, local.Backend, local.BackendKind, local.Location = "nagent", "local", "openai", ""
	if _, err := st.Upsert([]model.PricedRecord{rec, local}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Query(Filter{})
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %d", err, len(got))
	}
	if got[0].Runtime != "nagent" || got[0].Backend != "gemini-eu" || got[0].BackendKind != "vertex" || !got[0].LocationAssumed {
		t.Fatalf("%+v", got[0].UsageRecord)
	}
	if got[1].BackendKind != "openai" || got[1].LocationAssumed {
		t.Fatalf("%+v", got[1].UsageRecord)
	}
	// Reprice sees the stored kind and mark.
	seen := map[string]model.UsageRecord{}
	if _, err := st.Reprice(func(r model.UsageRecord) model.Cost { seen[r.Key] = r; return model.Cost{} }, true); err != nil {
		t.Fatal(err)
	}
	if r := seen[rec.Key]; r.BackendKind != "vertex" || !r.LocationAssumed || r.Runtime != "nagent" {
		t.Fatalf("reprice input: %+v", r)
	}
	if r := seen[local.Key]; r.BackendKind != "openai" {
		t.Fatalf("reprice input: %+v", r)
	}
}

func TestCountGemAgentRowsBySession(t *testing.T) {
	st, p := openTemp(t)
	mk := func(key, session, runtime string) model.PricedRecord {
		r := priced(key, time.Unix(1764400000, 0), model.SourceMain, model.Usage{Prompt: 1, Total: 1}, 0, false)
		r.SessionID, r.Runtime = session, runtime
		return r
	}
	recs := []model.PricedRecord{
		mk("projects/x/u1.jsonl@1", "u1", ""),          // ingested as gem-agent before ADR-0002
		mk("projects/x/u1.jsonl@2", "u1", "gem-agent"), // the same, by a later build
		mk("nagent:projects/x/u1.jsonl@1", "u1", "nagent"),
		mk("projects/y/g1.jsonl@1", "g1", "gem-agent"), // a real gem-agent session
	}
	if _, err := st.Upsert(recs); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if n, err := CountGemAgentRowsBySessionReadOnly(p, []string{"u1", "u2"}); err != nil || n != 2 {
		t.Fatalf("only gem-agent rows with a nagent session id count: %d %v", n, err)
	}
	if n, _ := CountGemAgentRowsBySessionReadOnly(p, nil); n != 0 {
		t.Fatalf("no ids: %d", n)
	}
	// More ids than one IN list may carry.
	ids := make([]string, 1201)
	for i := range ids {
		ids[i] = "none"
	}
	ids[1200] = "u1"
	if n, err := CountGemAgentRowsBySessionReadOnly(p, ids); err != nil || n != 2 {
		t.Fatalf("chunked: %d %v", n, err)
	}
}

// The rows doctor looks for were written by v0.2.5, before the runtime column
// existed: after migration their runtime is NULL, not 'gem-agent'. The count
// must take NULL as gem-agent's (ADR-0002 decision 3, as revised).
func TestCountGemAgentRowsBySessionSeesPreMigrationRows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "usage.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE TABLE usage_records (record_key TEXT PRIMARY KEY, ts INTEGER, host TEXT, session_id TEXT,
	 project TEXT, model TEXT, source TEXT, location TEXT, prompt_tokens INTEGER, output_tokens INTEGER,
	 thoughts_tokens INTEGER, cached_tokens INTEGER, total_tokens INTEGER, checksum_ok INTEGER, partial INTEGER,
	 cost_usd REAL, ingested_at INTEGER, tool_prompt_tokens INTEGER);
	 INSERT INTO usage_records VALUES ('projects/x/u1.jsonl@1', 1, 'h', 'u1', '/p', 'gemini-4-neon', 'main', '',
	 10, 1, 0, 0, 11, 1, 0, 0.1, 1, 0);
	 INSERT INTO usage_records VALUES ('projects/x/u1.jsonl@2', 2, 'h', 'u1', '/p', 'gemini-4-neon', 'risk', '',
	 10, 1, 0, 0, 11, 1, 0, 0.1, 1, 0);`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if n, err := CountGemAgentRowsBySessionReadOnly(p, []string{"u1"}); err != nil || n != 2 {
		t.Fatalf("pre-migration rows (runtime NULL) are gem-agent's: %d %v", n, err)
	}
}

// doctor asks through a read-only connection: a pre-migration store gains no
// column from being asked, its rows count as gem-agent's, and a path with a
// space (macOS's "Application Support") opens (design §5 item 3).
func TestCountGemAgentRowsBySessionReadOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Application Support")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "usage.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	old := `PRAGMA journal_mode=WAL;
	 CREATE TABLE usage_records (record_key TEXT PRIMARY KEY, ts INTEGER, host TEXT, session_id TEXT,
	 project TEXT, model TEXT, source TEXT, location TEXT, prompt_tokens INTEGER, output_tokens INTEGER,
	 thoughts_tokens INTEGER, cached_tokens INTEGER, total_tokens INTEGER, checksum_ok INTEGER, partial INTEGER,
	 cost_usd REAL, ingested_at INTEGER, tool_prompt_tokens INTEGER);
	 INSERT INTO usage_records VALUES ('projects/x/u1.jsonl@1', 1, 'h', 'u1', '/p', 'm', 'main', '', 1, 0, 0, 0, 1, 1, 0, 0, 1, 0);
	 INSERT INTO usage_records VALUES ('projects/y/g.jsonl@1', 1, 'h', 'g', '/p', 'm', 'main', '', 1, 0, 0, 0, 1, 1, 0, 0, 1, 0);`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before, _ := os.ReadFile(p)

	n, err := CountGemAgentRowsBySessionReadOnly(p, []string{"u1", "u2"})
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(before, after) {
		t.Fatal("asking must not change the store file")
	}
	db, _ = sql.Open("sqlite", p)
	defer db.Close()
	cols, err := tableColumns(db, "usage_records")
	if err != nil || cols["runtime"] {
		t.Fatalf("asking must not migrate: %v %v", cols, err)
	}

	// Migrated stores use the column.
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	r := priced("nagent:projects/x/u1.jsonl@1", time.Unix(1, 0), model.SourceMain, model.Usage{Prompt: 1, Total: 1}, 0, false)
	r.SessionID, r.Runtime = "u1", "nagent"
	if _, err := st.Upsert([]model.PricedRecord{r}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if n, err := CountGemAgentRowsBySessionReadOnly(p, []string{"u1"}); err != nil || n != 1 {
		t.Fatalf("a nagent row is not counted: %d %v", n, err)
	}
	if _, err := CountGemAgentRowsBySessionReadOnly(filepath.Join(dir, "absent.db"), []string{"u1"}); err == nil {
		t.Fatal("an absent store is an error to report, not zero")
	}
}

// A read-only connection to a WAL database would create -shm and -wal beside
// it; doctor must not leave files behind in the user's data dir. With a
// writer holding the database open, the uncheckpointed rows are still seen.
func TestReadOnlyCountLeavesNoSidecars(t *testing.T) {
	st, p := openTemp(t)
	r := priced("projects/x/u1.jsonl@1", time.Unix(1, 0), model.SourceMain, model.Usage{Prompt: 1, Total: 1}, 0, false)
	r.SessionID = "u1"
	if _, err := st.Upsert([]model.PricedRecord{r}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(p + side); err == nil {
			t.Fatalf("precondition: %s should be gone after Close", side)
		}
	}
	if n, err := CountGemAgentRowsBySessionReadOnly(p, []string{"u1"}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(p + side); err == nil {
			t.Fatalf("asking created %s", side)
		}
	}

	// A live writer: its -wal exists and holds a row not yet checkpointed.
	w, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r2 := r
	r2.Key = "projects/x/u1.jsonl@2"
	if _, err := w.Upsert([]model.PricedRecord{r2}); err != nil {
		t.Fatal(err)
	}
	if n, err := CountGemAgentRowsBySessionReadOnly(p, []string{"u1"}); err != nil || n != 2 {
		t.Fatalf("with a writer open the WAL's rows count too: %d %v", n, err)
	}
	// Through a link too: SQLite keeps the -wal beside the file it leads to.
	link := filepath.Join(t.TempDir(), "link.db")
	if err := os.Symlink(p, link); err != nil {
		t.Skip("no symlinks here")
	}
	if n, err := CountGemAgentRowsBySessionReadOnly(link, []string{"u1"}); err != nil || n != 2 {
		t.Fatalf("through a link: %d, %v", n, err)
	}
}

// A path is a path, not a DSN: a "?" in a directory name must not be read as
// the start of query parameters, which would put the store somewhere else.
func TestOpenTakesThePathLiterally(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "odd?name#x", "data")
	p := filepath.Join(dir, "usage.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	r := priced("k@1", time.Unix(1, 0), model.SourceMain, model.Usage{Prompt: 1, Total: 1}, 0, false)
	if _, err := st.Upsert([]model.PricedRecord{r}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
		t.Fatalf("the store must be at the path given: %v", err)
	}
	st, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got, _ := st.Query(Filter{}); len(got) != 1 {
		t.Fatalf("reopened store: %d rows", len(got))
	}
	if _, err := CountGemAgentRowsBySessionReadOnly(p, []string{"s1"}); err != nil {
		t.Fatalf("the read-only path takes the path literally too: %v", err)
	}
}

func TestFillProjectNamesOnlyOneFilesRowsWithoutAProject(t *testing.T) {
	st, _ := openTemp(t)
	ts := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	rec := func(key, project string) model.PricedRecord {
		r := priced(key, ts, model.SourceIntake, model.Usage{Prompt: 10, Output: 1, Total: 11}, 0.01, false)
		r.Project = project
		return r
	}
	base := "nagent:projects/-w-m/worker/c1.jsonl"
	if _, err := st.Upsert([]model.PricedRecord{
		rec(base+"@0", ""),
		rec(base+"@120", ""),
		rec(base+"@300", "/already/named"),
		rec("nagent:projects/-w-m/worker/c2.jsonl@0", ""),  // another file
		rec(base+"@x.jsonl@0", ""),                         // a name that starts with base@
		rec("nagent:projects/-w-m/worker/c1.jsonl2@0", ""), // a name that starts with base
	}); err != nil {
		t.Fatal(err)
	}

	n, err := st.FillProject(base, "/work/m")
	if err != nil || n != 2 {
		t.Fatalf("FillProject = %d, %v; want the two empty rows of c1", n, err)
	}
	got, err := st.Query(Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		base + "@0":                              "/work/m",
		base + "@120":                            "/work/m",
		base + "@300":                            "/already/named",
		"nagent:projects/-w-m/worker/c2.jsonl@0": "",
		base + "@x.jsonl@0":                      "",
		"nagent:projects/-w-m/worker/c1.jsonl2@0": "",
	}
	for _, r := range got {
		if r.Project != want[r.Key] {
			t.Errorf("%s: project %q, want %q", r.Key, r.Project, want[r.Key])
		}
	}
	if n, err := st.FillProject(base, "/other"); err != nil || n != 0 {
		t.Fatalf("a second fill changes nothing: %d %v", n, err)
	}
	if n, err := st.FillProject("", "/work/m"); err != nil || n != 0 {
		t.Fatalf("no key base: %d %v", n, err)
	}
	if n, err := st.FillProject("nagent:projects/-w-m/worker/c2.jsonl", ""); err != nil || n != 0 {
		t.Fatalf("no project: %d %v", n, err)
	}
}
