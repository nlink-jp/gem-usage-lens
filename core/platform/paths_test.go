package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultRootsFollowEachRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(GemAgentStateDirEnv, "")
	t.Setenv(NagentStateDirEnv, "")
	g, n, err := DefaultRoots()
	if err != nil {
		t.Fatal(err)
	}
	if g != (DefaultRoot{Path: filepath.Join(home, ".local", "state", "gem-agent", "sessions")}) {
		t.Fatalf("gem-agent default: %+v", g)
	}
	if n != (DefaultRoot{Path: filepath.Join(home, ".local", "state", "nagent", "sessions")}) {
		t.Fatalf("nagent default: %+v", n)
	}
	t.Setenv(GemAgentStateDirEnv, "/isolated/gem")
	t.Setenv(NagentStateDirEnv, "/isolated/nagent")
	g, n, _ = DefaultRoots()
	if g != (DefaultRoot{Path: filepath.Join("/isolated/gem", "sessions"), FromEnv: true}) {
		t.Fatalf("GEMAGENT_STATE_DIR must be honoured: %+v", g)
	}
	if n != (DefaultRoot{Path: filepath.Join("/isolated/nagent", "sessions"), FromEnv: true}) {
		t.Fatalf("NAGENT_STATE_DIR must be honoured: %+v", n)
	}
}

func TestConfigSearchPathsOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	dirs, err := ConfigSearchPaths()
	if err != nil {
		t.Fatal(err)
	}
	if dirs[0] != filepath.Join("/xdg", AppName) || dirs[1] != filepath.Join(home, ".config", AppName) {
		t.Fatalf("%v", dirs)
	}
	if runtime.GOOS == "darwin" && !strings.Contains(dirs[2], "Application Support") {
		t.Fatalf("macOS must also search Application Support: %v", dirs)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	dirs, _ = ConfigSearchPaths()
	if dirs[0] != filepath.Join(home, ".config", AppName) {
		t.Fatalf("without XDG, ~/.config first: %v", dirs)
	}
	p, found, _ := ConfigFilePath()
	if found || p != filepath.Join(home, ".config", AppName, ConfigFileName) {
		t.Fatalf("canonical when absent: %s %v", p, found)
	}
}

func TestDataDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	d, err := DataDir()
	if err != nil || !strings.HasPrefix(d, home) || !strings.HasSuffix(d, AppName) {
		t.Fatalf("%s %v", d, err)
	}
}

// A config that is there but out of reach is named, not passed over: passing
// it over would run on the built-in prices and no budget without a word.
func TestConfigFilePathNamesAConfigItMayNotReach(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", AppName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, ConfigFileName)
	if err := os.WriteFile(want, []byte("[budget]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.Stat(want); err == nil {
		t.Skip("directory modes do not bind here (root, or Windows)")
	}
	if got, found, err := ConfigFilePath(); err != nil || !found || got != want {
		t.Errorf("got %q found=%v err=%v, want %q", got, found, err, want)
	}
}
