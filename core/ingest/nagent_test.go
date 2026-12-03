package ingest

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nlink-jp/gem-usage-lens/core/collect"
	"github.com/nlink-jp/gem-usage-lens/core/pricing"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// A nagent session: main on a local server, risk on Vertex in us-central1's
// profile — but the header only knows main's (empty) location.
const nagentHead = `{"ts":"2026-11-30T16:14:27+09:00","kind":"session","data":{"schema":2,"version":"v0.1.3","model":"local","project":"/work/n","uses":[{"purpose":"main","backend":"local","backend_kind":"openai","model":"google/gemma-x"},{"purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash"}]}}` + "\n"

// 1M uncached prompt tokens on Vertex: $0.75 at global (gemini-3.7-flash).
const nagentRisk = `{"ts":"2026-11-30T16:22:04+09:00","kind":"usage","data":{"source":"risk","purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash","prompt":1000000,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":1000000}}` + "\n"

// A local call whose id, stripped of "google/", would match a Vertex model.
const nagentLocal = `{"ts":"2026-11-30T16:27:40+09:00","kind":"usage","data":{"source":"main","purpose":"main","backend":"local","backend_kind":"openai","model":"google/gemma-x","prompt":1000000,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":1000000}}` + "\n"

// A local call on a model no table knows.
const nagentLocalUnlisted = `{"ts":"2026-11-30T16:28:40+09:00","kind":"usage","data":{"source":"main","purpose":"main","backend":"local","backend_kind":"openai","model":"local-only-9b","prompt":10,"output":1,"thoughts":0,"cached":0,"tool_prompt":0,"total":11}}` + "\n"

// A nagent record with no kind and no use for its purpose: unknown.
const nagentUnknownKind = `{"ts":"2026-11-30T16:29:40+09:00","kind":"usage","data":{"source":"librarian","model":"gemini-99","prompt":10,"output":1,"thoughts":0,"cached":0,"tool_prompt":0,"total":11}}` + "\n"

const resumedLine = `{"ts":"2026-11-30T17:00:00+09:00","kind":"resumed","data":{"version":"v0.1.4"}}` + "\n"

// gemmaTable prices "gemma-x" as a Vertex model, so a local "google/gemma-x"
// would get a price if the kind did not stop it.
func gemmaTable() pricing.Table {
	t := pricing.Default()
	t["gemma-x"] = pricing.Flat(pricing.StandardRates(5, 5))
	return t
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func twoRoots(t *testing.T) (store.Store, []collect.Root, string, string) {
	t.Helper()
	gem, nag := t.TempDir(), t.TempDir()
	gp := filepath.Join(gem, "projects", "-work-proj", "g1.jsonl")
	np := filepath.Join(nag, "projects", "-work-n", "n1.jsonl")
	writeFile(t, gp, header+round)
	writeFile(t, np, nagentHead+nagentRisk+nagentLocal+nagentLocalUnlisted+nagentUnknownKind)
	st, err := store.Open(filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, []collect.Root{collect.GemAgentRoot(gem, collect.OriginDefault), collect.NagentRoot(nag, collect.OriginDefault)}, gp, np
}

func TestRunReadsBothRoots(t *testing.T) {
	st, roots, _, _ := twoRoots(t)
	res, err := Run(st, roots, gemmaTable(), "h")
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesScanned != 2 || res.ScannedByRoot["gem-agent"] != 1 || res.ScannedByRoot["nagent"] != 1 || res.NewRecords != 5 {
		t.Fatalf("%+v", res)
	}
	byKey := map[string]float64{}
	recs, _ := st.Query(store.Filter{})
	for _, r := range recs {
		byKey[r.Key] = r.Cost.ListPriceUSD
	}
	gemKey := "projects/-work-proj/g1.jsonl@" + itoa(len(header))
	if byKey[gemKey] != 0.75 {
		t.Fatalf("gem-agent record keeps its key form and price: %v", byKey)
	}
	riskKey := "nagent:projects/-work-n/n1.jsonl@" + itoa(len(nagentHead))
	localKey := "nagent:projects/-work-n/n1.jsonl@" + itoa(len(nagentHead+nagentRisk))
	if byKey[riskKey] != 0.75 {
		t.Fatalf("the Vertex risk call is priced at global (its region was assumed): %v", byKey)
	}
	if c, ok := byKey[localKey]; !ok || c != 0 {
		t.Fatalf("a local call is never priced, even when its stripped id is in the table: %v", byKey)
	}
	// Only the unknown-kind record is a missing price: the local models are not.
	if len(res.UnknownModels) != 1 || res.UnknownModels["gemini-99"] != 1 {
		t.Fatalf("unknown models: %+v", res.UnknownModels)
	}
}

func TestRunSkipsGemAgentFilesNamedLikeNagentKeys(t *testing.T) {
	st, roots, _, _ := twoRoots(t)
	writeFile(t, filepath.Join(roots[0].Path, "nagent:odd.jsonl"), header+round)
	res, err := Run(st, roots, pricing.Default(), "h")
	if err != nil {
		t.Fatal(err)
	}
	if res.SkippedFiles != 1 || res.ScannedByRoot["gem-agent"] != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestRunKeepsGoingWhenOneRootCannotBeListed(t *testing.T) {
	st, roots, _, _ := twoRoots(t)
	orig := discover
	t.Cleanup(func() { discover = orig })
	discover = func(root string) ([]string, error) {
		if root == roots[0].Path {
			return nil, errors.New("listing failed")
		}
		return orig(root)
	}
	res, err := Run(st, roots, pricing.Default(), "h")
	if err != nil {
		t.Fatal(err)
	}
	if res.RootErrors["gem-agent"] != "listing failed" || res.ScannedByRoot["nagent"] != 1 || res.NewRecords != 4 {
		t.Fatalf("%+v", res)
	}
}

// A file an earlier build read to the end has an unknown parse state. The
// first pass of this build learns it and stores it even though nothing was
// appended, so the next pass does not scan again (design §2.5).
func TestRunStoresALearnedStateWithoutNewBytes(t *testing.T) {
	st, roots, _, np := twoRoots(t)
	writeFile(t, np, nagentHead+nagentRisk+resumedLine)
	size := int64(len(nagentHead + nagentRisk + resumedLine))
	if err := st.SetIngestState(np, size, 1, size, collect.ParseState{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(st, roots, pricing.Default(), "h"); err != nil {
		t.Fatal(err)
	}
	_, _, ps, _ := st.IngestState(np)
	want := collect.ParseState{FirstResumed: int64(len(nagentHead + nagentRisk)), Known: true}
	if ps != want {
		t.Fatalf("stored state %+v, want %+v", ps, want)
	}
	// The appended call after the resume is assumed.
	writeFile(t, np, nagentHead+nagentRisk+resumedLine+nagentRisk)
	if _, err := Run(st, roots, pricing.Default(), "h"); err != nil {
		t.Fatal(err)
	}
	recs, _ := st.Query(store.Filter{})
	var assumed int
	for _, r := range recs {
		if r.LocationAssumed {
			assumed++
		}
	}
	if assumed != 1 {
		t.Fatalf("assumed records: %d", assumed)
	}
}

func TestRepriceLeavesNonVertexAtZeroAndUsesTheStoredRegion(t *testing.T) {
	st, roots, _, _ := twoRoots(t)
	if _, err := Run(st, roots, pricing.Default(), "h"); err != nil {
		t.Fatal(err)
	}
	// Reprice against a table that would price the local model if it could.
	res, err := Reprice(st, gemmaTable(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed != 0 {
		t.Fatalf("nothing should move: %+v", res)
	}
	if _, ok := res.UnknownModels["local-only-9b"]; ok {
		t.Fatalf("a local model is not a missing price: %+v", res.UnknownModels)
	}
	recs, _ := st.Query(store.Filter{})
	assumed := 0
	for _, r := range recs {
		if r.LocationAssumed {
			assumed++
		}
		if r.BackendKind == "openai" && r.Cost.ListPriceUSD != 0 {
			t.Fatalf("non-Vertex row priced: %+v", r)
		}
		if r.LocationAssumed && r.Model == "gemini-3.7-flash" && math.Abs(r.Cost.ListPriceUSD-0.75) > 1e-9 {
			t.Fatalf("an assumed region stays global: %+v", r)
		}
	}
	// The Vertex risk call and the unknown-kind call keep their mark: a
	// reprice that cleared it would leave nothing above to check.
	if assumed != 2 {
		t.Fatalf("assumed rows after reprice: %d, want 2", assumed)
	}
}

func TestRepriceAppliesAStoredNonGlobalRegion(t *testing.T) {
	st, roots, _, np := twoRoots(t)
	vertexMain := `{"ts":"2026-11-30T10:00:00+09:00","kind":"session","data":{"schema":2,"version":"v0.1.4","model":"gemini-3.7-flash","project":"/work/n","location":"us-central1","uses":[{"purpose":"main","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash"}]}}` + "\n" +
		`{"ts":"2026-11-30T10:00:05+09:00","kind":"usage","data":{"source":"main","purpose":"main","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash","prompt":1000000,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":1000000}}` + "\n"
	writeFile(t, np, vertexMain)
	if _, err := Run(st, roots, pricing.Table{}, "h"); err != nil { // nothing priced at ingest
		t.Fatal(err)
	}
	if _, err := Reprice(st, pricing.Default(), false); err != nil {
		t.Fatal(err)
	}
	recs, _ := st.Query(store.Filter{})
	for _, r := range recs {
		if r.Runtime == "nagent" && math.Abs(r.Cost.ListPriceUSD-0.825) > 1e-9 {
			t.Fatalf("us-central1 is 1.1× global: %+v", r)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// An evaluator-at-intake transcript (nagent design §15.7): no header, so its
// project comes from the `.project` marker of the project directory above
// worker/. Synthetic values.
const intakeChild = `{"ts":"2026-12-02T17:03:40+09:00","kind":"intake","data":{"entry_id":"e1","run_id":"r1","perspective":"provenance"}}` + "\n" +
	`{"ts":"2026-12-02T17:03:47+09:00","kind":"usage","data":{"source":"intake","purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash","prompt":1000000,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":1000000}}` + "\n"

func TestRunNamesTheProjectOfHeaderlessRowsStoredWithout(t *testing.T) {
	st, roots, _, _ := twoRoots(t)
	nag := roots[1].Path
	proj := filepath.Join(nag, "projects", "-work-m")
	cp := filepath.Join(proj, "worker", "c1.jsonl")
	writeFile(t, cp, intakeChild)
	// A marker that disagrees with the headed file's header: the header wins.
	writeFile(t, filepath.Join(nag, "projects", "-work-n", collect.MarkerFile), "/not/the/header\n")

	// What an earlier build stored: no marker was read, so no project.
	if _, err := Run(st, roots, gemmaTable(), "h"); err != nil {
		t.Fatal(err)
	}
	projectOf := func() map[string]string {
		recs, err := st.Query(store.Filter{Source: "intake"})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, r := range recs {
			m[r.Key] = r.Project
		}
		return m
	}
	for k, p := range projectOf() {
		if p != "" {
			t.Fatalf("%s: project %q before the marker exists", k, p)
		}
	}

	// The marker appears; the file is unchanged, yet its rows are named.
	writeFile(t, filepath.Join(proj, collect.MarkerFile), "/work/m\n")
	res, err := Run(st, roots, gemmaTable(), "h")
	if err != nil {
		t.Fatal(err)
	}
	if res.ProjectsFilled != 1 || res.NewRecords != 0 {
		t.Fatalf("filled %d, new %d; want 1 and 0", res.ProjectsFilled, res.NewRecords)
	}
	got := projectOf()
	if len(got) != 1 {
		t.Fatalf("intake rows: %v", got)
	}
	for k, p := range got {
		if p != "/work/m" {
			t.Fatalf("%s: project %q", k, p)
		}
	}

	// Nothing left to name; the headed file keeps its header's project.
	res, err = Run(st, roots, gemmaTable(), "h")
	if err != nil || res.ProjectsFilled != 0 {
		t.Fatalf("a third run names nothing: %d %v", res.ProjectsFilled, err)
	}
	all, _ := st.Query(store.Filter{})
	for _, r := range all {
		if r.Source != "intake" && r.Runtime == "nagent" && r.Project != "/work/n" {
			t.Fatalf("headed nagent row changed: %+v", r)
		}
	}
}
