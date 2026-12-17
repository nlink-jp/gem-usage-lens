// Package platform resolves where gem-agent and nagent keep their transcripts
// and where this tool keeps its config and store. The rest of the codebase
// depends only on these functions — never on hardcoded paths.
package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// AppName is the directory name used under every config/data root.
const AppName = "gem-usage-lens"

// GemAgentStateDirEnv and NagentStateDirEnv are each runtime's own override
// for its state root (gem-agent ADR-0022, which nagent inherits); honouring
// them here means an isolated runtime is measured where it writes.
const (
	GemAgentStateDirEnv = "GEMAGENT_STATE_DIR"
	NagentStateDirEnv   = "NAGENT_STATE_DIR"
)

// DefaultRoot is one runtime's inferred sessions root and whether the
// runtime's state-dir variable decided it.
type DefaultRoot struct {
	Path    string
	FromEnv bool
}

// DefaultRoots returns the directories gem-agent and nagent write transcripts
// under: `$<RUNTIME>_STATE_DIR/sessions` when the variable is set, otherwise
// `~/.local/state/<runtime>/sessions` (ADR-0002 decision 1). These are only
// defaults — config [sources] and the flags override them.
func DefaultRoots() (gemAgent, nagent DefaultRoot, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return DefaultRoot{}, DefaultRoot{}, err
	}
	return defaultRoot(GemAgentStateDirEnv, "gem-agent", home), defaultRoot(NagentStateDirEnv, "nagent", home), nil
}

func defaultRoot(env, dir, home string) DefaultRoot {
	if d := os.Getenv(env); d != "" {
		return DefaultRoot{Path: filepath.Join(d, "sessions"), FromEnv: true}
	}
	return DefaultRoot{Path: filepath.Join(home, ".local", "state", dir, "sessions")}
}

// ConfigSearchPaths lists the directories a config.toml is looked for, in
// order: `$XDG_CONFIG_HOME/gem-usage-lens`, `~/.config/gem-usage-lens`, and
// on macOS also `~/Library/Application Support/gem-usage-lens`. CLI users on
// macOS reach for ~/.config first; a file that exists but is silently not
// read is worse than none, so both homes are searched.
func ConfigSearchPaths() ([]string, error) {
	var out []string
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		out = append(out, filepath.Join(x, AppName))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	out = append(out, filepath.Join(home, ".config", AppName))
	if runtime.GOOS == "darwin" {
		out = append(out, filepath.Join(home, "Library", "Application Support", AppName))
	}
	return out, nil
}

// ConfigFileName is the config file's name inside a search directory.
const ConfigFileName = "config.toml"

// ConfigFilePath returns the first existing config.toml among the search
// paths (found=true), or the canonical location to create one (found=false). A
// path this process may not look at counts as found, so that loading it fails
// by name: passing it over would run on the defaults without a word.
func ConfigFilePath() (path string, found bool, err error) {
	dirs, err := ConfigSearchPaths()
	if err != nil {
		return "", false, err
	}
	for _, d := range dirs {
		p := filepath.Join(d, ConfigFileName)
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrPermission) || (err == nil && !fi.IsDir()) {
			return p, true, nil
		}
	}
	return filepath.Join(canonicalConfigDir(dirs), ConfigFileName), false, nil
}

// canonicalConfigDir is where a new config should be written: the XDG
// location when the user set one, else ~/.config.
func canonicalConfigDir(dirs []string) string {
	if len(dirs) == 0 {
		return "."
	}
	return dirs[0]
}

// DataDir returns where usage.db lives: `~/Library/Application Support/
// gem-usage-lens` on macOS, `$XDG_DATA_HOME/gem-usage-lens` (default
// `~/.local/share/gem-usage-lens`) elsewhere.
func DataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", AppName), nil
	}
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, AppName), nil
	}
	return filepath.Join(home, ".local", "share", AppName), nil
}
