package collect

import (
	"os"
	"path/filepath"
	"testing"
)

// forbid makes dir unlistable for the test, and skips where modes don't bind.
func forbid(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("directory modes do not bind here (root, or Windows)")
	}
}

// A root that is there but cannot be read is not an empty one: reporting it as
// empty made a run that read nothing look finished.
func TestDiscover_UnreadableRootIsAnError(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	writeAt(t, filepath.Join(root, "a", "s.jsonl"), "{}\n")
	t.Run("not listable", func(t *testing.T) {
		forbid(t, root)
		if files, err := Discover(root); err == nil {
			t.Errorf("got %d files and no error", len(files))
		}
	})
	t.Run("not a directory", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "sessions")
		writeAt(t, file, "x")
		if _, err := Discover(file); err == nil {
			t.Error("a file as the sessions root must be an error")
		}
	})
}

// A root that does not exist means the runtime has not run here, and an
// unreadable directory below a readable root is skipped as before.
func TestDiscover_MissingRootAndUnreadableSubtreeAreTolerated(t *testing.T) {
	dir := t.TempDir()
	if files, err := Discover(filepath.Join(dir, "absent")); err != nil || len(files) != 0 {
		t.Errorf("missing root: %d files, %v", len(files), err)
	}
	root := filepath.Join(dir, "sessions")
	writeAt(t, filepath.Join(root, "open", "s.jsonl"), "{}\n")
	writeAt(t, filepath.Join(root, "shut", "s.jsonl"), "{}\n")
	forbid(t, filepath.Join(root, "shut"))
	if files, err := Discover(root); err != nil || len(files) != 1 {
		t.Errorf("got %d files, %v; want the one readable transcript", len(files), err)
	}
}

// WalkDir does not enter a root that is itself a symlink, so a linked sessions
// directory read as empty. Paths stay under the link's own name: they are the
// keys of the ingest offsets and, relative to the root, of the records.
func TestDiscover_FollowsASymlinkedRoot(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	writeAt(t, filepath.Join(real, "a", "s.jsonl"), "{}\n")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	files, err := Discover(link)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(link, "a", "s.jsonl"); len(files) != 1 || files[0] != want {
		t.Fatalf("got %v, want %s", files, want)
	}
	if got := RelKey(link, files[0]); got != "a/s.jsonl" {
		t.Errorf("record keys would start with %q", got)
	}
}
