package collect

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// A nagent session whose main ran on a local server and whose risk ran on a
// Vertex profile: the header's location is empty (it is main's), so the risk
// call's region cannot be read (ADR-0002 decision 6).
const nagentLocalMain = `{"ts":"2026-11-30T16:14:27+09:00","kind":"session","data":{"schema":2,"version":"v0.1.3","model":"local-model","project":"/work/p","uses":[{"purpose":"main","backend":"local","backend_kind":"openai","model":"local-model"},{"purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-4-hydrogen"}]}}` + "\n" +
	`{"ts":"2026-11-30T16:22:04+09:00","kind":"usage","data":{"source":"risk","purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-4-hydrogen","prompt":255,"output":17,"thoughts":72,"cached":0,"tool_prompt":0,"total":344}}` + "\n" +
	`{"ts":"2026-11-30T16:27:40+09:00","kind":"usage","data":{"source":"main","purpose":"main","backend":"local","backend_kind":"openai","model":"google/gemma-4-26b-a4b","prompt":48567,"output":52,"thoughts":49,"cached":0,"tool_prompt":0,"total":48668}}` + "\n"

// A nagent session whose main ran on Vertex in us-central1, resumed once.
const nagentVertexMainHead = `{"ts":"2026-11-30T10:00:00+09:00","kind":"session","data":{"schema":2,"version":"v0.1.4","model":"gemini-4-neon","project":"/work/p","location":"us-central1","uses":[{"purpose":"main","backend":"gemini","backend_kind":"vertex","model":"gemini-4-neon"}]}}` + "\n" +
	`{"ts":"2026-11-30T10:00:05+09:00","kind":"usage","data":{"source":"main","purpose":"main","backend":"gemini","backend_kind":"vertex","model":"gemini-4-neon","prompt":100,"output":10,"thoughts":0,"cached":0,"tool_prompt":0,"total":110}}` + "\n"

const nagentResumed = `{"ts":"2026-11-30T11:00:00+09:00","kind":"resumed","data":{"version":"v0.1.4"}}` + "\n"

const nagentVertexMainAfter = `{"ts":"2026-11-30T11:00:05+09:00","kind":"usage","data":{"source":"main","purpose":"main","backend":"gemini","backend_kind":"vertex","model":"gemini-4-neon","prompt":200,"output":20,"thoughts":0,"cached":0,"tool_prompt":0,"total":220}}` + "\n"

func nagentRef(keyBase string) FileRef {
	return FileRef{Runtime: model.RuntimeNagent, KeyBase: NagentKeyPrefix + keyBase}
}

func TestParseNagentRecords(t *testing.T) {
	p := writeTemp(t, "7c1e.jsonl", nagentLocalMain)
	recs, st, err := ParseFile(p, nagentRef("projects/x/7c1e.jsonl"), "h")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || st.Records != 2 || st.ChecksumMismatch != 0 {
		t.Fatalf("records %d stats %+v", len(recs), st)
	}
	risk, main := recs[0], recs[1]
	if !strings.HasPrefix(risk.Key, "nagent:projects/x/7c1e.jsonl@") {
		t.Fatalf("key: %s", risk.Key)
	}
	if risk.Runtime != "nagent" || risk.Backend != "gemini" || risk.BackendKind != "vertex" {
		t.Fatalf("risk provenance: %+v", risk)
	}
	if risk.Location != "" || !risk.LocationAssumed {
		t.Fatalf("a Vertex call off main's backend in a local-main session has no region: %+v", risk)
	}
	if main.BackendKind != "openai" || main.Location != "" || main.LocationAssumed {
		t.Fatalf("a local call has no region and is not assumed: %+v", main)
	}
	if main.Model != "google/gemma-4-26b-a4b" {
		t.Fatalf("the model id is kept as written: %s", main.Model)
	}
	if st.LocationAssumed != 1 || st.KindUnknown != 0 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestParseGemAgentRecordsAreVertexWithTheHeaderLocation(t *testing.T) {
	p := writeTemp(t, "s.jsonl", modernLines)
	recs, st, err := ParseFile(p, gemRef("s.jsonl"), "h")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Runtime != "gem-agent" || r.Backend != "" || r.BackendKind != "vertex" || r.Location != "global" || r.LocationAssumed {
			t.Fatalf("gem-agent record: %+v", r)
		}
		if strings.HasPrefix(r.Key, NagentKeyPrefix) {
			t.Fatalf("gem-agent keys carry no prefix: %s", r.Key)
		}
	}
	if st.LocationAssumed != 0 || st.KindUnknown != 0 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestParseResumeEndsTheHeaderLocation(t *testing.T) {
	p := writeTemp(t, "r.jsonl", nagentVertexMainHead+nagentResumed+nagentVertexMainAfter)
	recs, st, err := ParseFile(p, nagentRef("r.jsonl"), "h")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("records: %d", len(recs))
	}
	if recs[0].Location != "us-central1" || recs[0].LocationAssumed {
		t.Fatalf("before the resume, main's header location applies: %+v", recs[0])
	}
	if recs[1].Location != "" || !recs[1].LocationAssumed {
		t.Fatalf("after the resume, the region is assumed: %+v", recs[1])
	}
	if st.LocationAssumed != 1 {
		t.Fatalf("stats: %+v", st)
	}
}

// An incremental pass cannot see a resume read by an earlier pass: the state
// carries it, and an unknown state is recovered by one scan (design §2.2).
func TestParseFromCarriesTheResumePosition(t *testing.T) {
	head := nagentVertexMainHead + nagentResumed
	p := writeTemp(t, "r.jsonl", head)
	ref := nagentRef("r.jsonl")
	_, _, off, ps, err := ParseFrom(p, ref, 0, ParseState{}, "h")
	if err != nil {
		t.Fatal(err)
	}
	wantFirst := int64(len(nagentVertexMainHead))
	if ps != (ParseState{FirstResumed: wantFirst, Known: true}) || off != int64(len(head)) {
		t.Fatalf("state after the first pass: %+v off %d", ps, off)
	}
	appendTo(t, p, nagentVertexMainAfter)

	for name, in := range map[string]ParseState{"stored": ps, "unknown, recovered by a scan": {}} {
		recs, _, _, got, err := ParseFrom(p, ref, off, in, "h")
		if err != nil {
			t.Fatal(err)
		}
		if len(recs) != 1 || recs[0].Location != "" || !recs[0].LocationAssumed {
			t.Fatalf("%s: the appended call comes after the resume: %+v", name, recs)
		}
		if got != (ParseState{FirstResumed: wantFirst, Known: true}) {
			t.Fatalf("%s: state %+v", name, got)
		}
	}

	// A wrong stored state is believed — that is what storing it means — so
	// the scan really is what recovers the unknown case above.
	recs, _, _, _, _ := ParseFrom(p, ref, off, NoResume, "h")
	if len(recs) != 1 || recs[0].LocationAssumed {
		t.Fatalf("a stored no-resume state must be used as stored: %+v", recs)
	}
}

func TestParseFromDoesNotScanGemAgent(t *testing.T) {
	p := writeTemp(t, "g.jsonl", modernLines+nagentResumed)
	_, _, off, _, err := ParseFrom(p, gemRef("g.jsonl"), 0, ParseState{}, "h")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, ps, err := ParseFrom(p, gemRef("g.jsonl"), off, ParseState{}, "h")
	if err != nil {
		t.Fatal(err)
	}
	if ps != NoResume {
		t.Fatalf("gem-agent never uses the resume position: %+v", ps)
	}
}

func TestParseFromDiscardsTheStateWhenTheFileShrank(t *testing.T) {
	p := writeTemp(t, "r.jsonl", nagentVertexMainHead+nagentVertexMainAfter)
	stale := ParseState{FirstResumed: 5, Known: true}
	recs, _, _, ps, err := ParseFrom(p, nagentRef("r.jsonl"), 1<<20, stale, "h")
	if err != nil {
		t.Fatal(err)
	}
	if ps != NoResume || len(recs) != 2 || recs[1].LocationAssumed {
		t.Fatalf("a reread from 0 must start with no resume: %+v %+v", ps, recs)
	}
}

func TestRootRefAndSkips(t *testing.T) {
	root := t.TempDir()
	g, n := GemAgentRoot(root, OriginDefault), NagentRoot(root, OriginDefault)
	path := filepath.Join(root, "projects", "x", "a.jsonl")
	if r := g.Ref(path); r != (FileRef{Runtime: "gem-agent", KeyBase: "projects/x/a.jsonl"}) {
		t.Fatalf("gem-agent ref: %+v", r)
	}
	if r := n.Ref(path); r != (FileRef{Runtime: "nagent", KeyBase: "nagent:projects/x/a.jsonl"}) {
		t.Fatalf("nagent ref: %+v", r)
	}
	odd := filepath.Join(root, "nagent:odd.jsonl")
	if !g.Skips(odd) || g.Skips(path) {
		t.Fatal("gem-agent skips exactly the names that would take nagent's key form")
	}
	if n.Skips(odd) {
		t.Fatal("nagent's own root never skips")
	}
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// failingReader serves data until fail bytes have been read, then errors.
type failingReader struct {
	*bytes.Reader
	fail int64
}

func (f *failingReader) Read(p []byte) (int, error) {
	pos, _ := f.Seek(0, io.SeekCurrent)
	if pos >= f.fail {
		return 0, errors.New("disk read failed")
	}
	if rem := f.fail - pos; int64(len(p)) > rem {
		p = p[:rem]
	}
	return f.Reader.Read(p)
}

func TestScanFirstResumedReportsAReadError(t *testing.T) {
	data := nagentVertexMainHead + nagentVertexMainAfter + nagentResumed
	r := &failingReader{Reader: bytes.NewReader([]byte(data)), fail: int64(len(nagentVertexMainHead))}
	if _, err := scanFirstResumed(r, int64(len(data))); err == nil {
		t.Fatal("a read error before the limit must not be taken for \"no resume\"")
	}
	ok := &failingReader{Reader: bytes.NewReader([]byte(data)), fail: int64(len(data)) + 1}
	if got, err := scanFirstResumed(ok, int64(len(data))); err != nil || got != int64(len(nagentVertexMainHead+nagentVertexMainAfter)) {
		t.Fatalf("%d %v", got, err)
	}
}
