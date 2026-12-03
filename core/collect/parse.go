package collect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// maxLineBytes bounds one transcript line. Transcripts embed tool output and
// base64 images, so lines can be large; an accounting record never is, but
// the reader has to get past the large ones.
const maxLineBytes = 64 * 1024 * 1024

// Header is the first record of a session file (gem-agent ADR-0005): what
// produced it and — since ADR-0057 §4 — which Vertex location it billed to.
type Header struct {
	Found    bool
	Schema   int
	Version  string
	Model    string
	Project  string
	Location string
	// Uses is nagent's assignment per purpose (nagent design §6.3); empty
	// for gem-agent.
	Uses []model.Use
}

// FileStats counts what one parse pass saw, for `verify` and `doctor`.
type FileStats struct {
	Records          int // usage records produced
	Legacy           int // main-loop records written before ADR-0057 (no source/model)
	LegacySide       int // legacy side-call records taken as a lower bound (had a model)
	Skipped          int // legacy side-call records dropped (no model to price with)
	ChecksumMismatch int // records where the buckets do not add up to total
	// ToolPromptDerived counts records whose tool-use prompt tokens were not
	// written by gem-agent and were filled from the checksum remainder.
	ToolPromptDerived int
	// KindUnknown counts records whose backend kind could not be resolved
	// (priced as Vertex); LocationAssumed counts Vertex records whose region
	// the transcript did not say (priced as global). ADR-0002 decisions 4, 6.
	KindUnknown     int
	LocationAssumed int

	// ProjectFromMarker is the project taken from the `.project` marker
	// because the header did not name one (MarkerProject), "" otherwise. It
	// is set on every pass, records or not, so ingest can name the project of
	// rows an earlier build stored without one.
	ProjectFromMarker string
}

// ParseState is what an incremental parse must remember about a file between
// passes: where its first `resumed` record is (ADR-0002 decision 6; design
// §2.2). An ingest pass reads only appended bytes, so a resume read in an
// earlier pass would otherwise be invisible to the next one. Known false means
// "not known yet"; Known with FirstResumed -1 means "there is none".
type ParseState struct {
	FirstResumed int64
	Known        bool
}

// NoResume is the state of a file known to have no resume yet.
var NoResume = ParseState{FirstResumed: -1, Known: true}

// FileRef names a transcript for parsing: the runtime whose root holds it and
// the base its record keys start with.
type FileRef struct {
	Runtime string
	KeyBase string
}

// Ref is the FileRef for path under this root: the root's key prefix plus the
// path relative to it (ADR-0002 decision 2).
func (r Root) Ref(path string) FileRef {
	return FileRef{Runtime: r.Name, KeyBase: r.KeyPrefix + RelKey(r.Path, path)}
}

// Skips reports whether path is a file this root does not read: under
// gem-agent's root, a relative path that starts with nagent's key prefix
// would produce nagent's key form, so it is counted and left alone rather
// than risk a collision (ADR-0002 decision 2). gem-agent never writes such a
// name.
func (r Root) Skips(path string) bool {
	return r.Name == model.RuntimeGemAgent && strings.HasPrefix(RelKey(r.Path, path), NagentKeyPrefix)
}

// rawLine mirrors the envelope of every transcript record. Unknown fields
// are ignored by encoding/json — that tolerance is what lets the parser
// survive schema drift.
type rawLine struct {
	TS   string          `json:"ts"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

type rawHeader struct {
	Schema   int      `json:"schema"`
	Version  string   `json:"version"`
	Model    string   `json:"model"`
	Project  string   `json:"project"`
	Location string   `json:"location"`
	Uses     []rawUse `json:"uses"`
}

// rawUse is one entry of a nagent header's `uses`. Location is not written by
// nagent today (nlink-jp/nagent#1); it is read when present.
type rawUse struct {
	Purpose     string `json:"purpose"`
	Backend     string `json:"backend"`
	BackendKind string `json:"backend_kind"`
	Location    string `json:"location"`
}

// rawUsage covers the ADR-0057 accounting record and the legacy side-call
// records (summary_usage etc.), which carry prompt/output and sometimes a
// model but never thoughts/cached/total.
type rawUsage struct {
	Source string `json:"source"`
	// Purpose, Backend and BackendKind are nagent's (design §6.3); Location
	// is read when present (nlink-jp/nagent#1). All empty for gem-agent.
	Purpose     string `json:"purpose"`
	Backend     string `json:"backend"`
	BackendKind string `json:"backend_kind"`
	Location    string `json:"location"`
	Model       string `json:"model"`
	Prompt      int64  `json:"prompt"`
	Output      int64  `json:"output"`
	Thoughts    int64  `json:"thoughts"`
	Cached      int64  `json:"cached"`
	// ToolPrompt is a pointer on purpose (gem-agent ADR-0066 §1): the key is
	// written always from v0.62.0, zero included, so its ABSENCE is the one
	// signal that the record predates the bucket and the remainder should be
	// derived. A present zero is a measured zero and is taken as written.
	ToolPrompt *int64 `json:"tool_prompt"`
	Total      int64  `json:"total"`
}

// ReadHeader reads the session header (the first line). A file whose first
// line is not a session record yields Found=false, not an error: the parse
// still runs, it just cannot fill in a legacy record's model.
func ReadHeader(path string) (Header, error) {
	f, err := os.Open(path)
	if err != nil {
		return Header{}, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	line, err := r.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Header{}, err
	}
	return parseHeader(line), nil
}

func parseHeader(line []byte) Header {
	var raw rawLine
	if err := json.Unmarshal(bytes.TrimSpace(line), &raw); err != nil || raw.Kind != "session" {
		return Header{}
	}
	var h rawHeader
	if err := json.Unmarshal(raw.Data, &h); err != nil {
		return Header{}
	}
	hdr := Header{Found: true, Schema: h.Schema, Version: h.Version, Model: h.Model, Project: h.Project, Location: h.Location}
	for _, u := range h.Uses {
		hdr.Uses = append(hdr.Uses, model.Use{Purpose: u.Purpose, Backend: u.Backend, BackendKind: u.BackendKind, Location: u.Location})
	}
	return hdr
}

// ParseFile parses a whole transcript from the start.
func ParseFile(path string, ref FileRef, host string) ([]model.UsageRecord, FileStats, error) {
	recs, st, _, _, err := ParseFrom(path, ref, 0, ParseState{}, host)
	return recs, st, err
}

// ParseFrom reads a transcript starting at byte offset and returns its usage
// records, the parse statistics, the new offset to persist and the parse
// state to persist with it. Transcripts are append-only JSONL, so a
// previously recorded offset lands on a line boundary; a file that has shrunk
// below offset (rewritten) is re-read from the start. Only complete lines
// advance the offset: a torn last line — a record the runtime was still
// writing — is left for the next pass, so it is neither lost nor counted twice.
//
// ref names the runtime and the key base (see model.UsageRecord.Key); host
// stamps provenance. The header is re-read on every pass because a legacy
// record takes its model from it, and an incremental pass never sees line one.
// A file whose header names no project — or that has no header — takes it from
// the `.project` marker (MarkerProject).
//
// ps is the state stored for the file. Reading from 0 — a new file, or one
// that shrank — discards it and starts with no resume. Reading from further in
// with an unknown state (a file first read before ADR-0002) scans [0, offset)
// once for nagent; gem-agent's records never use the resume position, so its
// files are not scanned (design §2.2).
func ParseFrom(path string, ref FileRef, offset int64, ps ParseState, host string) (recs []model.UsageRecord, st FileStats, newOffset int64, newState ParseState, err error) {
	hdr, err := ReadHeader(path)
	if err != nil {
		return nil, st, 0, ps, err
	}
	var fromMarker string
	if hdr.Project == "" {
		fromMarker = MarkerProject(path)
		hdr.Project = fromMarker
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, st, 0, ps, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, st, 0, ps, err
	}
	size := fi.Size()
	if offset < 0 || offset > size {
		offset = 0
	}
	switch {
	case offset == 0 || ref.Runtime != model.RuntimeNagent:
		ps = NoResume
	case !ps.Known:
		first, err := scanFirstResumed(f, offset)
		if err != nil {
			return nil, st, 0, ps, err
		}
		ps = ParseState{FirstResumed: first, Known: true}
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, st, 0, ps, err
		}
	}
	sess := model.SessionFacts{Runtime: ref.Runtime, Location: hdr.Location, Uses: hdr.Uses, FirstResumed: ps.FirstResumed}
	recs, st, consumed, err := parseReader(f, hdr, &sess, ref, SessionID(path), host, offset)
	st.ProjectFromMarker = fromMarker
	return recs, st, offset + consumed, ParseState{FirstResumed: sess.FirstResumed, Known: true}, err
}

// scanFirstResumed returns the offset of the first `resumed` record that
// starts before limit, or -1. It reads from the start of r and leaves r
// positioned wherever it stopped; the caller seeks afterwards.
func scanFirstResumed(r io.ReadSeeker, limit int64) (int64, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return -1, err
	}
	br := bufio.NewReaderSize(r, 256*1024)
	var pos int64
	for pos < limit {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return -1, nil // the end before limit: nothing more to find
		}
		if err != nil {
			// A failed read is not "no resume": storing that would pin the
			// answer for good. The file is skipped this pass (design §2.2).
			return -1, err
		}
		start := pos
		pos += int64(len(line))
		if len(line) > maxLineBytes || !bytes.Contains(line, []byte(`"resumed"`)) {
			continue
		}
		var raw rawLine
		if json.Unmarshal(bytes.TrimSpace(line), &raw) == nil && raw.Kind == kindResumed {
			return start, nil
		}
	}
	return -1, nil
}

// kindResumed is the record a nagent (and gem-agent) resume appends.
const kindResumed = "resumed"

// parseReader is the testable core of ParseFrom. start is the absolute byte
// offset of the reader's first byte, used to key records; consumed is how many
// bytes of complete lines were processed. sess carries what the header said
// and is updated when a nagent file's first resume goes by.
func parseReader(r io.Reader, hdr Header, sess *model.SessionFacts, ref FileRef, sessionID, host string, start int64) (recs []model.UsageRecord, st FileStats, consumed int64, err error) {
	br := bufio.NewReaderSize(r, 256*1024)
	var pos int64
	for {
		line, rerr := br.ReadBytes('\n')
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				// A partial final line (no newline yet) stays unconsumed.
				break
			}
			if errors.Is(rerr, bufio.ErrBufferFull) {
				// Unreachable with ReadBytes (it grows), kept for clarity.
				return recs, st, consumed, rerr
			}
			return recs, st, consumed, rerr
		}
		lineStart := start + pos
		pos += int64(len(line))
		consumed = pos
		if len(line) > maxLineBytes {
			continue
		}
		if rec, ok := parseLine(line, hdr, sess, ref, sessionID, host, lineStart, &st); ok {
			recs = append(recs, rec)
		}
	}
	return recs, st, consumed, nil
}

// parseLine turns one transcript line into a record when it is an
// accounting record. It also recognises the pre-ADR-0057 shapes.
func parseLine(line []byte, hdr Header, sess *model.SessionFacts, ref FileRef, sessionID, host string, lineStart int64, st *FileStats) (model.UsageRecord, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return model.UsageRecord{}, false
	}
	var raw rawLine
	if err := json.Unmarshal(line, &raw); err != nil {
		return model.UsageRecord{}, false // tolerant: skip malformed lines
	}

	var u rawUsage
	var src model.Source
	var partial bool
	switch raw.Kind {
	case kindResumed:
		if sess.Runtime == model.RuntimeNagent && sess.FirstResumed < 0 {
			sess.FirstResumed = lineStart
		}
		return model.UsageRecord{}, false
	case "usage":
		if err := json.Unmarshal(raw.Data, &u); err != nil {
			return model.UsageRecord{}, false
		}
		src = model.Source(u.Source)
		if u.Source == "" {
			// Pre-0057 main-loop round: source and model live in the header.
			src = model.SourceMain
			partial = true
			st.Legacy++
			if u.Model == "" {
				u.Model = hdr.Model
			}
		}
	case "summary_usage", "web_search", "web_fetch", "agentic_search_usage":
		// Since ADR-0057 §3 these are descriptive and carry no tokens; before
		// it they carried prompt/output only. A token-bearing one is legacy.
		if err := json.Unmarshal(raw.Data, &u); err != nil {
			return model.UsageRecord{}, false
		}
		if u.Prompt == 0 && u.Output == 0 {
			return model.UsageRecord{}, false
		}
		if u.Model == "" {
			st.Skipped++ // nothing to price it with; counted, not guessed
			return model.UsageRecord{}, false
		}
		src = legacySideSource(raw.Kind)
		partial = true
		st.LegacySide++
	default:
		return model.UsageRecord{}, false
	}

	usage := model.Usage{Prompt: u.Prompt, Output: u.Output, Thoughts: u.Thoughts, Cached: u.Cached, Total: u.Total}
	if u.ToolPrompt != nil {
		usage.ToolPrompt = *u.ToolPrompt // written by gem-agent: trust it, even at zero
	} else if derived := usage.WithDerivedToolPrompt(); derived.ToolPrompt != usage.ToolPrompt {
		usage = derived
		st.ToolPromptDerived++
	}
	if !usage.ChecksumOK() {
		st.ChecksumMismatch++
	}
	facts := model.RecordFacts{Purpose: u.Purpose, Backend: u.Backend, BackendKind: u.BackendKind, Location: u.Location, Offset: lineStart}
	kind := model.ResolveKind(facts, *sess)
	if kind == model.KindUnknown {
		st.KindUnknown++
	}
	location, assumed := model.ResolveLocation(kind, facts, *sess)
	if assumed {
		st.LocationAssumed++
	}
	st.Records++
	return model.UsageRecord{
		Key:       ref.KeyBase + "@" + strconv.FormatInt(lineStart, 10),
		Timestamp: parseTime(raw.TS),
		Host:      host,
		SessionID: sessionID,
		Project:   hdr.Project,
		Model:     u.Model,
		Source:    src,
		Runtime:   ref.Runtime,
		Backend:   u.Backend,
		// BackendKind is stored as resolved, so a later reprice prices from
		// the same decision without the transcript (design §2.4).
		BackendKind:     kind,
		Location:        location,
		LocationAssumed: assumed,
		Partial:         partial,
		Usage:           usage,
	}, true
}

func legacySideSource(kind string) model.Source {
	switch kind {
	case "summary_usage":
		return model.SourceSummarizeFile
	case "web_search":
		return model.SourceWebSearch
	case "web_fetch":
		return model.SourceWebFetch
	default:
		return model.SourceFileSearch
	}
}

// parseTime parses the record timestamp (RFC 3339 with an offset), returning
// the zero time on failure — the record is still kept; a missing timestamp
// should not drop spend.
func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
