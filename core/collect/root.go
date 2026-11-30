package collect

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// Origins say where a Root's path came from, for `doctor` (ADR-0002 decision 1).
const (
	OriginDefault = "default"
	OriginEnv     = "env"
	OriginConfig  = "config"
	OriginFlag    = "flag"
)

// NagentKeyPrefix opens every nagent record's key. gem-agent's keys carry no
// prefix, so the stores written before ADR-0002 keep their keys (decision 2).
const NagentKeyPrefix = "nagent:"

// Root is one runtime's sessions directory as this run reads it.
type Root struct {
	Name      string // model.RuntimeGemAgent | model.RuntimeNagent
	Path      string
	KeyPrefix string // "" for gem-agent, NagentKeyPrefix for nagent
	Origin    string // OriginDefault | OriginEnv | OriginConfig | OriginFlag
}

// GemAgentRoot and NagentRoot build the two roots with their key prefixes.
func GemAgentRoot(path, origin string) Root {
	return Root{Name: model.RuntimeGemAgent, Path: path, Origin: origin}
}

func NagentRoot(path, origin string) Root {
	return Root{Name: model.RuntimeNagent, Path: path, KeyPrefix: NagentKeyPrefix, Origin: origin}
}

// CheckOverlap refuses two roots that are the same directory or where one
// lies inside the other: Discover would then find one file under both, and
// the two key forms would count it twice (ADR-0002 decision 1). Paths are
// compared after resolving symlinks, and — because macOS's default file
// system ignores case, which a string comparison cannot see — also by
// walking the longer path's ancestors with os.SameFile. A root with an empty
// path is not read and cannot overlap.
func CheckOverlap(a, b Root) error {
	if a.Path == "" || b.Path == "" {
		return nil
	}
	pa, pb := canonical(a.Path), canonical(b.Path)
	if within(pa, pb) || within(pb, pa) || sameAncestor(pa, pb) || sameAncestor(pb, pa) {
		return fmt.Errorf("the %s sessions root (%s) and the %s sessions root (%s) overlap: one file would be counted twice — point them at separate directories", a.Name, a.Path, b.Name, b.Path)
	}
	return nil
}

// canonical returns the absolute path with symlinks resolved; a path that
// cannot be resolved (it does not exist) is compared as its cleaned absolute
// form.
func canonical(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}

// within reports whether child is parent or lies under it.
func within(child, parent string) bool {
	if child == parent {
		return true
	}
	if !strings.HasSuffix(parent, string(filepath.Separator)) {
		parent += string(filepath.Separator)
	}
	return strings.HasPrefix(child, parent)
}

// sameAncestor reports whether short is, as a file, long itself or one of
// long's ancestors. Both must exist to be compared this way.
func sameAncestor(long, short string) bool {
	fs, err := os.Stat(short)
	if err != nil {
		return false
	}
	for p := long; ; p = filepath.Dir(p) {
		if fi, err := os.Stat(p); err == nil && os.SameFile(fi, fs) {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}
