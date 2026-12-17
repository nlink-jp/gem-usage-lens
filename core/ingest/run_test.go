package ingest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/collect"
	"github.com/nlink-jp/gem-usage-lens/core/pricing"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

func lastIngest(t *testing.T, path string) store.Freshness {
	t.Helper()
	var f store.Freshness
	if err := store.View(context.Background(), path, func(r store.Reader) (err error) { f, err = r.Freshness(); return }); err != nil {
		t.Fatal(err)
	}
	return f
}

// age makes everything stored so far look an hour old, so that what a later
// run writes is told apart from it.
func age(t *testing.T, path string) int64 {
	t.Helper()
	old := time.Now().Add(-time.Hour).Unix()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		"UPDATE usage_records SET ingested_at = ?", "UPDATE ingest_state SET updated_at = ?", "UPDATE ingest_runs SET finished_at = ?",
	} {
		if _, err := db.Exec(q, old); err != nil {
			t.Fatal(err)
		}
	}
	return old
}

// A run that read every root is recorded even when it found nothing new; a
// root that does not exist is a runtime that is not used. A run that could not
// read a root is not recorded: the store may lack what is in it.
func TestRunRecordsTheRunsThatReadEveryRoot(t *testing.T) {
	_, roots, _, _ := twoRoots(t)
	path := filepath.Join(t.TempDir(), "usage.db")
	run := func(roots []collect.Root) Result {
		t.Helper()
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		res, err := Run(st, roots, pricing.Default(), "h")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run(roots); res.NewRecords == 0 {
		t.Fatal("the fixture has records")
	}

	old := age(t, path)
	file := filepath.Join(t.TempDir(), "a-file")
	writeFile(t, file, "x")
	// There is something new to store as well: it must not make the store look
	// current.
	appendNew(t, roots[0])
	broken := []collect.Root{roots[0], collect.NagentRoot(file, collect.OriginFlag)}
	if res := run(broken); len(res.RootErrors) != 1 {
		t.Fatalf("the broken root should be reported: %+v", res)
	}
	if f := lastIngest(t, path); f.LastIngest.Unix() != old {
		t.Error("a run that could not read a root moved the last ingest")
	}

	absent := []collect.Root{roots[0], collect.NagentRoot(filepath.Join(t.TempDir(), "absent"), collect.OriginDefault)}
	if res := run(absent); res.NewRecords != 0 || res.FilesChanged != 0 {
		t.Fatalf("nothing was new: %+v", res)
	}
	if f := lastIngest(t, path); f.LastIngest.Unix() <= old {
		t.Error("a complete run that found nothing new was not recorded")
	}
}

// appendNew adds a transcript with one call under root.
func appendNew(t *testing.T, root collect.Root) {
	t.Helper()
	writeFile(t, filepath.Join(root.Path, "projects", "-work-proj", "g2.jsonl"), header+round)
}
