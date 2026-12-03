package collect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// The shape nagent's evaluator at intake writes (nagent cmd/workerintake.go,
// design §15.7): no header; per perspective an `intake` record naming the
// entry and perspective, then the call's `usage` with source "intake". A call
// that spent nothing leaves the `intake` record alone. Synthetic values.
const intakeChild = `{"ts":"2026-12-02T17:03:40+09:00","kind":"intake","data":{"entry_id":"e1","run_id":"r1","perspective":"provenance"}}` + "\n" +
	`{"ts":"2026-12-02T17:03:47+09:00","kind":"usage","data":{"source":"intake","purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-4-hydrogen","prompt":870,"output":49,"thoughts":444,"cached":0,"tool_prompt":0,"total":1363}}` + "\n" +
	`{"ts":"2026-12-02T17:03:48+09:00","kind":"intake","data":{"entry_id":"e1","run_id":"r1","perspective":"scope"}}` + "\n"

// The shape nagent's measuring tool writes (observed 2026-12-03): no header,
// only `usage` records with source "intake".
const intakeMeasure = `{"ts":"2026-12-02T17:03:50+09:00","kind":"usage","data":{"source":"intake","purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-4-hydrogen","prompt":864,"output":51,"thoughts":240,"cached":0,"tool_prompt":0,"total":1155}}` + "\n"

func writeAt(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMarkerProject(t *testing.T) {
	type tc struct {
		name  string
		setup func(t *testing.T, proj string) string // returns the transcript path
		want  string
	}
	cases := []tc{
		{"marker beside the transcript", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n")
			return filepath.Join(proj, "s.jsonl")
		}, "/work/m"},
		{"under worker/, the project's marker one level up", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n")
			return filepath.Join(proj, "worker", "s.jsonl")
		}, "/work/m"},
		{"under worker/, a marker of its own comes first", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n")
			writeAt(t, filepath.Join(proj, "worker", MarkerFile), "/work/w\n")
			return filepath.Join(proj, "worker", "s.jsonl")
		}, "/work/w"},
		{"another subdirectory does not look up", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n")
			return filepath.Join(proj, "other", "s.jsonl")
		}, ""},
		{"no marker", func(t *testing.T, proj string) string {
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"first line only, space trimmed", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "  /work/with space  \nsecond line\n")
			return filepath.Join(proj, "s.jsonl")
		}, "/work/with space"},
		{"no trailing newline", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m")
			return filepath.Join(proj, "s.jsonl")
		}, "/work/m"},
		{"empty", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "\n")
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"a control character in the line", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/\x1b[31mred\n")
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"a bidi override in the line", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/\u202emoc.txt\n")
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"a leading BOM", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "\ufeff/work/m\n")
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"a line separator", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\u2028x\n")
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"non-ASCII letters are kept", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/作業\n")
			return filepath.Join(proj, "s.jsonl")
		}, "/work/作業"},
		{"not UTF-8", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/\xff\xfe\n")
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"larger than the bound, even with a short first line", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n"+strings.Repeat("x", maxMarkerBytes))
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"exactly the bound", func(t *testing.T, proj string) string {
			writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n"+strings.Repeat("x", maxMarkerBytes-len("/work/m\n")))
			return filepath.Join(proj, "s.jsonl")
		}, "/work/m"},
		{"a directory named like the marker", func(t *testing.T, proj string) string {
			if err := os.MkdirAll(filepath.Join(proj, MarkerFile), 0o700); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(proj, "s.jsonl")
		}, ""},
		{"a symlink is not followed", func(t *testing.T, proj string) string {
			target := writeAt(t, filepath.Join(t.TempDir(), "elsewhere"), "/work/linked\n")
			if err := os.Symlink(target, filepath.Join(proj, MarkerFile)); err != nil {
				t.Skip("symlinks unavailable:", err)
			}
			return filepath.Join(proj, "s.jsonl")
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			proj := filepath.Join(t.TempDir(), "projects", "-work-m")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			if got := MarkerProject(c.setup(t, proj)); got != c.want {
				t.Fatalf("MarkerProject = %q, want %q", got, c.want)
			}
		})
	}
}

func TestParseIntakeChildTakesProjectFromMarker(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "projects", "-work-m")
	writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n")
	p := writeAt(t, filepath.Join(proj, "worker", "c1.jsonl"), intakeChild)

	recs, st, err := ParseFile(p, nagentRef("projects/-work-m/worker/c1.jsonl"), "h")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || st.Records != 1 || st.ChecksumMismatch != 0 {
		t.Fatalf("one usage record expected (the intake records are not usage): %d %+v", len(recs), st)
	}
	r := recs[0]
	if r.Source != model.SourceIntake || r.Project != "/work/m" || r.Runtime != model.RuntimeNagent {
		t.Fatalf("record: %+v", r)
	}
	if r.Model != "gemini-4-hydrogen" || r.BackendKind != model.KindVertex || r.Usage.Total != 1363 {
		t.Fatalf("record: %+v", r)
	}
	// Neither the record nor a header says the region: priced global, assumed.
	if r.Location != "" || !r.LocationAssumed {
		t.Fatalf("region: %+v", r)
	}
	if st.ProjectFromMarker != "/work/m" {
		t.Fatalf("ProjectFromMarker = %q", st.ProjectFromMarker)
	}
}

func TestParseMeasureFileTakesProjectFromMarker(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "projects", "-work-nagent-intakemeasure")
	writeAt(t, filepath.Join(proj, MarkerFile), "/work/nagent/intakemeasure\n")
	p := writeAt(t, filepath.Join(proj, "m1.jsonl"), intakeMeasure)

	recs, st, err := ParseFile(p, nagentRef("projects/-work-nagent-intakemeasure/m1.jsonl"), "h")
	if err != nil || len(recs) != 1 {
		t.Fatalf("%v %d", err, len(recs))
	}
	if recs[0].Project != "/work/nagent/intakemeasure" || recs[0].Source != model.SourceIntake {
		t.Fatalf("record: %+v", recs[0])
	}
	if st.ProjectFromMarker != "/work/nagent/intakemeasure" {
		t.Fatalf("ProjectFromMarker = %q", st.ProjectFromMarker)
	}
}

func TestParseFromReportsMarkerProjectWithNothingAppended(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "projects", "-work-m")
	writeAt(t, filepath.Join(proj, MarkerFile), "/work/m\n")
	p := writeAt(t, filepath.Join(proj, "m1.jsonl"), intakeMeasure)

	_, _, off, ps, err := ParseFrom(p, nagentRef("projects/-work-m/m1.jsonl"), 0, ParseState{}, "h")
	if err != nil {
		t.Fatal(err)
	}
	recs, st, _, _, err := ParseFrom(p, nagentRef("projects/-work-m/m1.jsonl"), off, ps, "h")
	if err != nil || len(recs) != 0 {
		t.Fatalf("%v %d", err, len(recs))
	}
	if st.ProjectFromMarker != "/work/m" {
		t.Fatalf("a pass with nothing appended still names the project: %q", st.ProjectFromMarker)
	}
}

func TestHeaderProjectWinsOverMarker(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "projects", "-work-p")
	writeAt(t, filepath.Join(proj, MarkerFile), "/somewhere/else\n")
	p := writeAt(t, filepath.Join(proj, "7c1e.jsonl"), nagentLocalMain)

	recs, st, err := ParseFile(p, nagentRef("projects/-work-p/7c1e.jsonl"), "h")
	if err != nil || len(recs) == 0 {
		t.Fatalf("%v %d", err, len(recs))
	}
	for _, r := range recs {
		if r.Project != "/work/p" {
			t.Fatalf("the header's project is kept: %+v", r)
		}
	}
	if st.ProjectFromMarker != "" {
		t.Fatalf("ProjectFromMarker = %q, want none", st.ProjectFromMarker)
	}
}

func TestHeaderWithoutProjectTakesMarker(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "projects", "-work-p")
	writeAt(t, filepath.Join(proj, MarkerFile), "/work/p\n")
	noProject := strings.Replace(nagentLocalMain, `"project":"/work/p",`, "", 1)
	p := writeAt(t, filepath.Join(proj, "7c1e.jsonl"), noProject)

	recs, st, err := ParseFile(p, nagentRef("projects/-work-p/7c1e.jsonl"), "h")
	if err != nil || len(recs) == 0 {
		t.Fatalf("%v %d", err, len(recs))
	}
	if recs[0].Project != "/work/p" || st.ProjectFromMarker != "/work/p" {
		t.Fatalf("record %+v, ProjectFromMarker %q", recs[0], st.ProjectFromMarker)
	}
}

func TestHeaderlessWithoutMarkerKeepsProjectEmpty(t *testing.T) {
	p := writeTemp(t, "m1.jsonl", intakeMeasure)
	recs, st, err := ParseFile(p, nagentRef("m1.jsonl"), "h")
	if err != nil || len(recs) != 1 {
		t.Fatalf("%v %d", err, len(recs))
	}
	if recs[0].Project != "" || st.ProjectFromMarker != "" {
		t.Fatalf("record %+v, ProjectFromMarker %q", recs[0], st.ProjectFromMarker)
	}
}
