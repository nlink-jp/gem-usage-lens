package collect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckOverlap(t *testing.T) {
	base := t.TempDir()
	mk := func(rel string) string {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gem := mk("gem/sessions")
	nag := mk("nagent/sessions")
	link := filepath.Join(base, "link")
	if err := os.Symlink(gem, link); err != nil {
		t.Fatal(err)
	}
	// "sessions2" shares a string prefix with "sessions" but is a sibling.
	sibling := mk("gem/sessions2")

	cases := []struct {
		name     string
		a, b     string
		overlaps bool
	}{
		{"separate", gem, nag, false},
		{"sibling with a shared string prefix", gem, sibling, false},
		{"same", gem, gem, true},
		{"nested", gem, filepath.Join(gem, "projects"), true},
		{"nested the other way", filepath.Dir(gem), gem, true},
		{"same through a symlink", gem, link, true},
		{"one root missing", gem, filepath.Join(base, "absent"), false},
		{"one root empty", gem, "", false},
	}
	for _, c := range cases {
		err := CheckOverlap(GemAgentRoot(c.a, OriginDefault), NagentRoot(c.b, OriginDefault))
		if (err != nil) != c.overlaps {
			t.Errorf("%s: overlap=%v, err=%v", c.name, c.overlaps, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "gem-agent") || !strings.Contains(err.Error(), "nagent")) {
			t.Errorf("%s: the error must name both roots: %v", c.name, err)
		}
	}
}

// On a case-insensitive file system the same directory can be named with a
// different case; the string comparison cannot see it, os.SameFile can.
func TestCheckOverlapIgnoresCaseWhereTheFileSystemDoes(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "Sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "sessions")
	if _, err := os.Stat(other); err != nil {
		t.Skip("case-sensitive file system: the two names are different directories")
	}
	if err := CheckOverlap(GemAgentRoot(dir, OriginDefault), NagentRoot(other, OriginDefault)); err == nil {
		t.Fatal("the same directory named in another case must overlap")
	}
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckOverlap(GemAgentRoot(dir, OriginDefault), NagentRoot(filepath.Join(base, "SESSIONS", "projects"), OriginDefault)); err == nil {
		t.Fatal("a child named in another case must overlap its parent")
	}
}

func TestRootConstructors(t *testing.T) {
	if r := GemAgentRoot("/g", OriginFlag); r.Name != "gem-agent" || r.KeyPrefix != "" || r.Origin != OriginFlag {
		t.Fatalf("%+v", r)
	}
	if r := NagentRoot("/n", OriginEnv); r.Name != "nagent" || r.KeyPrefix != NagentKeyPrefix || r.Origin != OriginEnv {
		t.Fatalf("%+v", r)
	}
}
