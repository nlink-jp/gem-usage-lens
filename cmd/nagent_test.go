package cmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// env points HOME, the config search path and both runtimes' state dirs at
// temporary directories, so a command run here touches nothing of the user's.
type env struct {
	gemRoot, nagentRoot string
}

func newEnv(t *testing.T) env {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg-data"))
	gem, nag := filepath.Join(home, "gem-state"), filepath.Join(home, "nagent-state")
	t.Setenv("GEMAGENT_STATE_DIR", gem)
	t.Setenv("NAGENT_STATE_DIR", nag)
	return env{gemRoot: filepath.Join(gem, "sessions"), nagentRoot: filepath.Join(nag, "sessions")}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// capture runs fn with os.Stdout redirected and returns what it printed.
func capture(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	ferr := fn()
	w.Close()
	os.Stdout = orig
	return <-done, ferr
}

func ts(t time.Time) string { return t.Format(time.RFC3339) }

func gemTranscript(at time.Time) string {
	return `{"ts":"` + ts(at) + `","kind":"session","data":{"schema":2,"version":"v0.108.1","model":"gemini-3.7-flash","project":"/w/g","location":"global"}}` + "\n" +
		`{"ts":"` + ts(at) + `","kind":"usage","data":{"source":"main","model":"gemini-3.7-flash","prompt":1000000,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":1000000}}` + "\n"
}

// nagentTranscript: main on a local server, risk on Vertex (region unknown).
func nagentTranscript(at time.Time) string {
	return `{"ts":"` + ts(at) + `","kind":"session","data":{"schema":2,"version":"v0.1.4","model":"local-m","project":"/w/n","uses":[{"purpose":"main","backend":"local","backend_kind":"openai","model":"local-m"},{"purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash"}]}}` + "\n" +
		`{"ts":"` + ts(at) + `","kind":"usage","data":{"source":"risk","purpose":"risk","backend":"gemini","backend_kind":"vertex","model":"gemini-3.7-flash","prompt":1000000,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":1000000}}` + "\n" +
		`{"ts":"` + ts(at) + `","kind":"usage","data":{"source":"main","purpose":"main","backend":"local","backend_kind":"openai","model":"local-m","prompt":500,"output":0,"thoughts":0,"cached":0,"tool_prompt":0,"total":500}}` + "\n"
}

const nagentSession = "5d0c7a2e-1111-4222-8333-444455556666"

func (e env) write(t *testing.T, at time.Time) {
	put(t, filepath.Join(e.gemRoot, "projects", "-w-g", "1b3f9c2e-aaaa-4bbb-8ccc-ddddeeeeffff.jsonl"), gemTranscript(at))
	put(t, filepath.Join(e.nagentRoot, "projects", "-w-n", nagentSession+".jsonl"), nagentTranscript(at))
}

func TestEndToEndScopeAndExcluded(t *testing.T) {
	e := newEnv(t)
	now := time.Now().Truncate(time.Second)
	e.write(t, now)
	if out, err := capture(t, func() error { return runIngest(nil) }); err != nil || !strings.Contains(out, "gem-agent 1, nagent 1") {
		t.Fatalf("ingest: %v\n%s", err, out)
	}

	out, err := capture(t, func() error { return runReport([]string{"--summary", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Records  int     `json:"records"`
		Total    int64   `json:"total_tokens"`
		USD      float64 `json:"total_usd"`
		Unpriced int     `json:"unpriced_records"`
		Excluded map[string]struct {
			Records int   `json:"records"`
			Tokens  int64 `json:"tokens"`
		} `json:"excluded"`
		Assumed int `json:"location_assumed_records"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s.Records != 2 || s.Total != 2000000 || s.USD != 1.5 || s.Unpriced != 0 {
		t.Fatalf("the default scope is the two Vertex calls: %+v", s)
	}
	if s.Excluded["openai"].Records != 1 || s.Excluded["openai"].Tokens != 500 || s.Assumed != 1 {
		t.Fatalf("excluded / assumed: %+v", s)
	}

	// The budget counts the Vertex calls only, in both bases.
	out, err = capture(t, func() error { return runBudget([]string{"--json", "--limit-tokens", "4000000"}) })
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Cost   struct{ Used float64 } `json:"cost"`
		Tokens struct{ Used float64 } `json:"tokens"`
	}
	if err := json.Unmarshal([]byte(out), &b); err != nil || b.Cost.Used != 1.5 || b.Tokens.Used != 2000000 {
		t.Fatalf("budget: %v %+v\n%s", err, b, out)
	}

	// A table over local calls only shows the column and n/a for its cost.
	out, err = capture(t, func() error { return runReport([]string{"--backend-kind", "openai", "--group-by", "backend"}) })
	if err != nil || !strings.Contains(out, "NON-VERTEX") || !strings.Contains(out, "excluded: vertex 2 call(s), 2000000 tokens — outside --backend-kind openai") {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "not in the Vertex cost") {
		t.Fatalf("calls left out of the openai scope are Vertex calls; the line must not say otherwise:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if (strings.HasPrefix(line, "local") || strings.HasPrefix(line, "TOTAL")) && !strings.HasSuffix(strings.TrimSpace(line), "n/a") {
			t.Fatalf("a row and a TOTAL of local calls only have no Vertex cost: %q\n%s", line, out)
		}
	}
	out, err = capture(t, func() error { return runReport([]string{"--group-by", "backend"}) })
	if err != nil || !strings.Contains(out, "excluded: openai 1 call(s), 500 tokens — not in the Vertex cost") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := capture(t, func() error { return runReport([]string{"--backend-kind", "anthropic"}) }); err == nil {
		t.Fatal("an unknown --backend-kind must fail")
	}
}

// --compare loads the previous period separately; it gets the same scope.
func TestCompareScopesBothPeriods(t *testing.T) {
	e := newEnv(t)
	now := time.Now().Truncate(time.Second)
	e.write(t, now.Add(-36*time.Hour)) // the previous period: one Vertex call each, one local
	put(t, filepath.Join(e.gemRoot, "projects", "-w-g", "cur.jsonl"), gemTranscript(now.Add(-1*time.Hour)))
	if _, err := capture(t, func() error { return runIngest(nil) }); err != nil {
		t.Fatal(err)
	}
	out, err := capture(t, func() error { return runReport([]string{"--compare", "--since", "1d", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Current, Previous struct{ Records int }
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if c.Current.Records != 1 || c.Previous.Records != 2 {
		t.Fatalf("the local call must not count in the previous period: %+v\n%s", c, out)
	}
}

func TestVerifyNeedsOneRootOnly(t *testing.T) {
	e := newEnv(t)
	if _, err := capture(t, func() error { return runVerify(nil) }); err == nil {
		t.Fatal("both roots empty must fail")
	}
	put(t, filepath.Join(e.nagentRoot, "projects", "-w-n", nagentSession+".jsonl"), nagentTranscript(time.Now()))
	out, err := capture(t, func() error { return runVerify(nil) })
	if err != nil {
		t.Fatalf("one root with transcripts is enough: %v\n%s", err, out)
	}
	if !strings.Contains(out, "LOC-ASSUMED") || !strings.Contains(out, nagentSession) {
		t.Fatalf("the assumed region is a finding to list: %s", out)
	}
}

func TestDoctorReportsOverlapSkippedAndMisIngested(t *testing.T) {
	e := newEnv(t)
	e.write(t, time.Now())
	put(t, filepath.Join(e.gemRoot, "nagent:odd.jsonl"), gemTranscript(time.Now()))

	// A build that read one root at a time, pointed at nagent's root as its
	// only root, stored nagent's calls as gem-agent's.
	other := t.TempDir()
	if _, err := capture(t, func() error {
		return runIngest([]string{"--sessions-root", e.nagentRoot, "--nagent-sessions-root", other})
	}); err != nil {
		t.Fatal(err)
	}
	out, err := capture(t, func() error { return runDoctor(nil) })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"from env; 2 transcript(s)", "from env; 1 transcript(s)", "1 file(s) named like nagent's keys", "2 row(s) stored as gem-agent's belong to nagent sessions"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor must say %q:\n%s", want, out)
		}
	}

	out, err = capture(t, func() error { return runDoctor([]string{"--nagent-sessions-root", e.gemRoot}) })
	if err == nil || !strings.Contains(out, "[OVERLAP]") {
		t.Fatalf("overlapping roots: %v\n%s", err, out)
	}
	if _, err := capture(t, func() error { return runIngest([]string{"--nagent-sessions-root", e.gemRoot + "/projects"}) }); err == nil {
		t.Fatal("ingest must refuse nested roots")
	}
}
