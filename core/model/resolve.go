package model

// Backend kinds (ADR-0002 decision 4). A record's kind decides whether it is
// priced: only Vertex calls are, and a kind that could not be resolved is
// treated as Vertex, because a budget monitor that counts too much is safer
// than one that counts too little.
const (
	KindVertex  = "vertex"
	KindOpenAI  = "openai"
	KindUnknown = "unknown"
)

// Priced reports whether a record of this kind is priced from the Vertex rate
// table, warned about when its model is missing, and inside the default
// (Vertex) scope. "" is a row stored before ADR-0002 — always gem-agent, which
// calls only Vertex. Every one of those questions is answered here and
// nowhere else.
func Priced(kind string) bool {
	return kind == KindVertex || kind == KindUnknown || kind == ""
}

// Use is one entry of a nagent header's `uses`: the profile one purpose ran on.
type Use struct {
	Purpose     string
	Backend     string
	BackendKind string
	Location    string // not written by nagent today (nlink-jp/nagent#1)
}

// SessionFacts is what the transcript says about the session as a whole.
type SessionFacts struct {
	Runtime  string // RuntimeGemAgent | RuntimeNagent
	Location string // the header's location — the main profile's in nagent
	Uses     []Use
	// FirstResumed is the byte offset of the file's first `resumed` record,
	// or -1 when there is none. A resume appends without rewriting the
	// header, and the main profile's region may have changed at it.
	FirstResumed int64
}

// MainBackend is the backend main ran on, or "" when the header has no uses.
func (s SessionFacts) MainBackend() string {
	for _, u := range s.Uses {
		if u.Purpose == "main" {
			return u.Backend
		}
	}
	return ""
}

func (s SessionFacts) use(purpose string) (Use, bool) {
	for _, u := range s.Uses {
		if u.Purpose == purpose {
			return u, true
		}
	}
	return Use{}, false
}

// RecordFacts is what one usage record says about where it ran.
type RecordFacts struct {
	Purpose     string
	Backend     string
	BackendKind string
	Location    string // not written by nagent today (nlink-jp/nagent#1)
	Offset      int64  // the byte offset the record's line starts at
}

// ResolveKind decides a record's backend kind, in the order of ADR-0002
// decision 4: the record's own kind; the header's use for its purpose;
// vertex for gem-agent; otherwise unknown.
func ResolveKind(r RecordFacts, s SessionFacts) string {
	if r.BackendKind != "" {
		return r.BackendKind
	}
	if u, ok := s.use(r.Purpose); ok && r.Purpose != "" && u.BackendKind != "" {
		return u.BackendKind
	}
	if s.Runtime == RuntimeGemAgent {
		return KindVertex
	}
	return KindUnknown
}

// ResolveLocation decides the Vertex location a record billed in, in the
// order of ADR-0002 decision 6, and whether it had to be assumed. A call that
// is not priced has no region.
//
//  1. the record's own location;
//  2. the header's location — which is the main profile's — when the record
//     ran on main's backend and comes before the first resume (an empty
//     header location is still decided here, as the ADR says: nagent's Vertex
//     profiles always have one);
//  3. for gem-agent, the header's location, as before ADR-0002;
//  4. otherwise "", priced as global, and assumed.
func ResolveLocation(kind string, r RecordFacts, s SessionFacts) (location string, assumed bool) {
	if !Priced(kind) {
		return "", false
	}
	if r.Location != "" {
		return r.Location, false
	}
	if r.Backend != "" && r.Backend == s.MainBackend() && (s.FirstResumed < 0 || r.Offset < s.FirstResumed) {
		return s.Location, false
	}
	if s.Runtime == RuntimeGemAgent {
		return s.Location, false
	}
	return "", true
}
