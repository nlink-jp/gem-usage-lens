package aggregate

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

func scoped(key, runtime, backend, kind string, tokens int64, cost float64, assumed bool) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{
			Key: key, Timestamp: time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC), Model: "m", Source: model.SourceMain,
			Runtime: runtime, Backend: backend, BackendKind: kind, LocationAssumed: assumed,
			Usage: model.Usage{Prompt: tokens, Total: tokens},
		},
		Cost: model.Cost{ListPriceUSD: cost},
	}
}

// One of each: an old gem-agent row (empty fields), a nagent Vertex call with
// an assumed region, a nagent local call, an unknown-kind nagent call.
func mixed() []model.PricedRecord {
	return []model.PricedRecord{
		scoped("g", "", "", "", 100, 1.0, false),
		scoped("v", "nagent", "gemini", "vertex", 200, 2.0, true),
		scoped("o", "nagent", "local", "openai", 400, 0, false),
		scoped("u", "nagent", "", "unknown", 800, 0.5, false),
	}
}

func keys(recs []model.PricedRecord) string {
	var ks []string
	for _, r := range recs {
		ks = append(ks, r.Key)
	}
	return strings.Join(ks, ",")
}

func TestParseScope(t *testing.T) {
	for in, want := range map[string]Scope{"": ScopeVertex, "vertex": ScopeVertex, "openai": ScopeOpenAI, "all": ScopeAll} {
		if got, err := ParseScope(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseScope("anthropic"); err == nil || !strings.Contains(err.Error(), ScopeValues) {
		t.Fatalf("an unknown value must fail and list the accepted ones: %v", err)
	}
}

func TestPartition(t *testing.T) {
	cases := map[Scope][2]string{
		ScopeVertex: {"g,v,u", "o"},
		ScopeOpenAI: {"o", "g,v,u"},
		ScopeAll:    {"g,v,o,u", ""},
	}
	for scope, want := range cases {
		in, out := Partition(mixed(), scope)
		if keys(in) != want[0] || keys(out) != want[1] {
			t.Errorf("%s: in %q out %q, want %q %q", scope, keys(in), keys(out), want[0], want[1])
		}
	}
}

func TestMixedRowCountsNonVertexApart(t *testing.T) {
	rows, err := Aggregate(mixed(), []Dimension{ByDay}, time.UTC)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %d", err, len(rows))
	}
	r := rows[0]
	if r.Records != 4 || r.CostUSD != 3.5 || r.NonVertexRecords != 1 || r.NonVertexTokens != 400 || r.OnlyNonVertex() {
		t.Fatalf("%+v", r)
	}
	local, _ := Aggregate(mixed()[2:3], []Dimension{ByDay}, time.UTC)
	if !local[0].OnlyNonVertex() {
		t.Fatalf("a row of local calls only has no Vertex cost at all: %+v", local[0])
	}
}

func TestRowJSONAlwaysCarriesNonVertexKeys(t *testing.T) {
	in, _ := Partition(mixed(), ScopeVertex)
	rows, _ := Aggregate(in, []Dimension{ByDay}, time.UTC)
	b, _ := json.Marshal(rows[0])
	for _, k := range []string{`"non_vertex_records":0`, `"non_vertex_tokens":0`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s missing from %s", k, b)
		}
	}
}

func TestSummaryExcludedAndAssumed(t *testing.T) {
	in, out := Partition(mixed(), ScopeVertex)
	s := Summarize(in, out, time.UTC)
	if s.Records != 3 || s.TotalTokens != 1100 || s.TotalUSD != 3.5 {
		t.Fatalf("in-scope totals: %+v", s)
	}
	if len(s.Excluded) != 1 || s.Excluded["openai"] != (KindCount{Records: 1, Tokens: 400}) {
		t.Fatalf("excluded: %+v", s.Excluded)
	}
	if s.LocationAssumedRecords != 1 {
		t.Fatalf("assumed: %d", s.LocationAssumedRecords)
	}

	// Both keys are written when there is nothing to report.
	empty := Summarize(nil, nil, time.UTC)
	b, _ := json.Marshal(empty)
	for _, k := range []string{`"excluded":{}`, `"location_assumed_records":0`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s missing from %s", k, b)
		}
	}
}

func TestUnpricedIgnoresNonVertexInEveryScope(t *testing.T) {
	local := scoped("o", "nagent", "local", "openai", 400, 0, false)
	unknownZero := scoped("u", "nagent", "", "unknown", 10, 0, false)
	in, _ := Partition([]model.PricedRecord{local, unknownZero}, ScopeAll)
	s := Summarize(in, nil, time.UTC)
	if s.UnpricedRecords != 1 || s.UnpricedModels["m"] != 1 {
		t.Fatalf("only the unknown-kind $0 call is unpriced: %+v", s)
	}
}

func TestGroupByRuntimeBackendKind(t *testing.T) {
	dims, err := ParseDimensions("runtime,backend,backend_kind")
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := Aggregate(mixed(), dims, time.UTC)
	var got []string
	for _, r := range rows {
		got = append(got, r.Key)
	}
	want := "gem-agent|(none)|vertex,nagent|(none)|unknown,nagent|gemini|vertex,nagent|local|openai"
	if strings.Join(got, ",") != want {
		t.Fatalf("%s\nwant %s", strings.Join(got, ","), want)
	}
	if _, err := ParseDimensions("profile"); err == nil || !strings.Contains(err.Error(), "backend_kind") {
		t.Fatalf("the error lists the new dimensions: %v", err)
	}
}
