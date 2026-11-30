package model

import "testing"

// nagentSession is a nagent header whose main ran on a local server and whose
// risk ran on Vertex — the shape that leaves risk calls without a region.
func nagentSession(location string, firstResumed int64, uses ...Use) SessionFacts {
	return SessionFacts{Runtime: RuntimeNagent, Location: location, Uses: uses, FirstResumed: firstResumed}
}

var (
	mainVertex = Use{Purpose: "main", Backend: "gemini", BackendKind: KindVertex}
	mainLocal  = Use{Purpose: "main", Backend: "local", BackendKind: KindOpenAI}
	riskVertex = Use{Purpose: "risk", Backend: "gemini-eu", BackendKind: KindVertex}
)

func TestPriced(t *testing.T) {
	for kind, want := range map[string]bool{KindVertex: true, KindUnknown: true, "": true, KindOpenAI: false, "anthropic": false} {
		if Priced(kind) != want {
			t.Errorf("Priced(%q) = %v", kind, !want)
		}
	}
}

func TestResolveKindOrder(t *testing.T) {
	cases := []struct {
		name string
		r    RecordFacts
		s    SessionFacts
		want string
	}{
		{"1: the record's own kind wins over the header", RecordFacts{Purpose: "main", BackendKind: KindOpenAI}, nagentSession("", -1, mainVertex), KindOpenAI},
		{"2: the header's use for the purpose", RecordFacts{Purpose: "risk"}, nagentSession("", -1, mainLocal, riskVertex), KindVertex},
		{"2: a purpose the header does not list falls through", RecordFacts{Purpose: "librarian"}, nagentSession("", -1, mainLocal), KindUnknown},
		{"2: an empty purpose does not match", RecordFacts{}, nagentSession("", -1, Use{Purpose: "", BackendKind: KindOpenAI}), KindUnknown},
		{"3: gem-agent is vertex", RecordFacts{}, SessionFacts{Runtime: RuntimeGemAgent, FirstResumed: -1}, KindVertex},
		{"4: nagent with nothing to go on is unknown", RecordFacts{}, nagentSession("", -1), KindUnknown},
	}
	for _, c := range cases {
		if got := ResolveKind(c.r, c.s); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestResolveLocationOrder(t *testing.T) {
	type want struct {
		loc     string
		assumed bool
	}
	cases := []struct {
		name string
		kind string
		r    RecordFacts
		s    SessionFacts
		want want
	}{
		{"not priced: no region, not assumed", KindOpenAI, RecordFacts{Backend: "local"}, nagentSession("", -1, mainLocal), want{"", false}},
		{"1: the record's own location", KindVertex, RecordFacts{Backend: "gemini-eu", Location: "europe-west4"}, nagentSession("", -1, mainLocal, riskVertex), want{"europe-west4", false}},
		{"2: main's backend before any resume", KindVertex, RecordFacts{Backend: "gemini", Offset: 100}, nagentSession("us-central1", -1, mainVertex), want{"us-central1", false}},
		{"2: main's backend before the first resume", KindVertex, RecordFacts{Backend: "gemini", Offset: 100}, nagentSession("us-central1", 500, mainVertex), want{"us-central1", false}},
		{"2: an empty header location is decided here, not assumed", KindVertex, RecordFacts{Backend: "gemini"}, nagentSession("", -1, mainVertex), want{"", false}},
		{"2 skipped: after the first resume", KindVertex, RecordFacts{Backend: "gemini", Offset: 500}, nagentSession("us-central1", 500, mainVertex), want{"", true}},
		{"2 skipped: another backend than main's", KindVertex, RecordFacts{Backend: "gemini-eu"}, nagentSession("", -1, mainLocal, riskVertex), want{"", true}},
		{"2 skipped: an empty backend never matches an empty main", KindUnknown, RecordFacts{}, nagentSession("us-central1", -1), want{"", true}},
		{"3: gem-agent keeps the header's location", KindVertex, RecordFacts{}, SessionFacts{Runtime: RuntimeGemAgent, Location: "us-east5", FirstResumed: -1}, want{"us-east5", false}},
		{"3: gem-agent before ADR-0057 location stays empty, not assumed", "", RecordFacts{}, SessionFacts{Runtime: RuntimeGemAgent, FirstResumed: -1}, want{"", false}},
	}
	for _, c := range cases {
		loc, assumed := ResolveLocation(c.kind, c.r, c.s)
		if loc != c.want.loc || assumed != c.want.assumed {
			t.Errorf("%s: (%q, %v), want (%q, %v)", c.name, loc, assumed, c.want.loc, c.want.assumed)
		}
	}
}
