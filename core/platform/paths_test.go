package platform

import (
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
