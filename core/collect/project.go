package collect

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// MarkerFile is the file gem-agent and nagent write in each project's
// sessions directory, holding the project's path on one line.
const MarkerFile = ".project"

// maxMarkerBytes bounds a marker read. A project path is far shorter; a larger
// file is not a marker this build understands and is not used.
const maxMarkerBytes = 4096

// workerSubdir is where nagent puts the transcripts of the children its worker
// starts, under the project's directory (nagent design §13.4). The marker
// stays in the project's directory, one level up.
const workerSubdir = "worker"

// MarkerProject returns the project path the marker beside the transcript at
// path names, or "" when there is none it can use. It is the project of a
// transcript whose header does not say — nagent's evaluator at intake and its
// measuring tool write usage records without a header (nagent design §15.7;
// docs/en/intake-usage-design.md §3.1). The marker in the transcript's own
// directory is read first, then, for a transcript under `worker/`, the one in
// the directory above.
func MarkerProject(path string) string {
	dir := filepath.Dir(path)
	if p := readMarker(filepath.Join(dir, MarkerFile)); p != "" {
		return p
	}
	if filepath.Base(dir) == workerSubdir {
		return readMarker(filepath.Join(filepath.Dir(dir), MarkerFile))
	}
	return ""
}

// readMarker reads a marker as data from outside: a regular file (a symlink is
// not followed), at most maxMarkerBytes, its first line with the surrounding
// space trimmed. Anything else — too large, not UTF-8, a control or formatting
// character in the line (unsafeRune), empty — yields "".
func readMarker(path string) string {
	li, err := os.Lstat(path)
	if err != nil || !li.Mode().IsRegular() {
		return ""
	}
	// O_NONBLOCK: a FIFO swapped in after the Lstat must not block the open
	// waiting for a writer; SameFile below then refuses it.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	// The file opened must be the one inspected, not something swapped in
	// for it between the two calls.
	if fi, err := f.Stat(); err != nil || !os.SameFile(li, fi) {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, maxMarkerBytes+1))
	if err != nil || len(b) > maxMarkerBytes {
		return ""
	}
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || !utf8.Valid(b) {
		return ""
	}
	for _, r := range string(b) {
		if unsafeRune(r) {
			return ""
		}
	}
	return string(b)
}

// unsafeRune reports a character a project name printed in a table must not
// carry: control characters (Cc), formatting characters such as the bidi
// overrides, zero-width characters and the BOM (Cf), and the line and
// paragraph separators (Zl, Zp).
func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}
