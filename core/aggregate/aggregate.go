// Package aggregate rolls priced records up by one or more dimensions.
package aggregate

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/calendar"
	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// Dimension is a group-by key.
type Dimension string

const (
	ByHour    Dimension = "hour"
	ByDay     Dimension = "day"
	ByWeek    Dimension = "week"
	ByMonth   Dimension = "month"
	BySession Dimension = "session"
	ByProject Dimension = "project"
	ByModel   Dimension = "model"
	BySource  Dimension = "source"
	// ADR-0002 decision 5: which runtime, profile and kind a call ran on.
	ByRuntime     Dimension = "runtime"
	ByBackend     Dimension = "backend"
	ByBackendKind Dimension = "backend_kind"
)

// DimensionValues lists the accepted --group-by values, for help and errors.
const DimensionValues = "hour|day|week|month|session|project|model|source|runtime|backend|backend_kind"

// noBackend is how a record that names no backend — every gem-agent record —
// shows when grouped by backend.
const noBackend = "(none)"

// Scope is which records a tally counts (ADR-0002 decision 5): by default the
// priced (Vertex) calls only, so the totals are the Vertex bill's.
type Scope string

const (
	ScopeVertex Scope = "vertex" // model.Priced kinds: vertex, unknown, and rows from before ADR-0002
	ScopeOpenAI Scope = "openai"
	ScopeAll    Scope = "all"
)

// ScopeValues lists the accepted --backend-kind values, for help text.
const ScopeValues = "vertex|openai|all"

// ParseScope validates a --backend-kind value; "" is the default scope.
func ParseScope(s string) (Scope, error) {
	switch Scope(s) {
	case "":
		return ScopeVertex, nil
	case ScopeVertex, ScopeOpenAI, ScopeAll:
		return Scope(s), nil
	}
	return "", fmt.Errorf("unknown --backend-kind %q (want %s)", s, ScopeValues)
}

// Partition splits records into those the scope counts and those it leaves
// out, keeping the order of each. Pure.
func Partition(recs []model.PricedRecord, scope Scope) (in, out []model.PricedRecord) {
	for _, r := range recs {
		if scope.includes(r.BackendKind) {
			in = append(in, r)
		} else {
			out = append(out, r)
		}
	}
	return in, out
}

func (s Scope) includes(kind string) bool {
	switch s {
	case ScopeAll:
		return true
	case ScopeOpenAI:
		return kind == model.KindOpenAI
	default:
		return model.Priced(kind)
	}
}

// KindCount is what a scope left out of one kind: records and billed tokens.
type KindCount struct {
	Records int   `json:"records"`
	Tokens  int64 `json:"tokens"`
}

// Excluded counts the left-out records by kind. Never nil, so the JSON key is
// always an object ({} when nothing was left out).
func Excluded(out []model.PricedRecord) map[string]KindCount {
	m := map[string]KindCount{}
	for _, r := range out {
		kind := r.BackendKind
		if kind == "" {
			kind = model.KindVertex
		}
		c := m[kind]
		c.Records++
		c.Tokens += r.Usage.BilledTokens()
		m[kind] = c
	}
	return m
}

// Row is one aggregated bucket. Part of the `report --json` contract the GUI
// decodes — change in lockstep with gem-usage-lens-gui.
type Row struct {
	Key              string  `json:"key"`
	Records          int     `json:"records"`
	PromptTokens     int64   `json:"prompt_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	ThoughtsTokens   int64   `json:"thoughts_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`      // the share of prompt served from cache
	ToolPromptTokens int64   `json:"tool_prompt_tokens"` // built-in tool results fed back as input (priced as input; free on web_search)
	TotalTokens      int64   `json:"total_tokens"`       // prompt + output + thoughts + tool prompt (the total Vertex counts)
	CostUSD          float64 `json:"cost_usd"`
	// PartialRecords counts records recovered from pre-ADR-0057 transcripts,
	// whose files never recorded risk/compaction spend: a bucket with any is
	// a lower bound.
	PartialRecords int `json:"partial_records"`
	// FirstRecord / LastRecord bound the bucket's records in time (RFC 3339,
	// whole seconds, in the aggregation location). Written always, "" when
	// no record carried a timestamp (an "unknown" bucket, a DenseTimeRows
	// filler) — no omitempty, so a consumer can tell "no timestamp" from
	// "a CLI that predates the key". For a session row they are its start
	// and last activity — since gem-agent ADR-0071 (v0.66.0) the session id
	// is a UUID and no longer says when the session began.
	FirstRecord string `json:"first_record"`
	LastRecord  string `json:"last_record"`
	// NonVertexRecords / NonVertexTokens count the bucket's records that are
	// not priced (ADR-0002 decisions 5 and 7). Written always — 0 in the
	// default scope — so the GUI can rely on the key. CostUSD is the sum of
	// stored costs, and non-Vertex costs are 0, so it is the Vertex part.
	NonVertexRecords int   `json:"non_vertex_records"`
	NonVertexTokens  int64 `json:"non_vertex_tokens"`

	first, last time.Time // the unformatted bounds, for SortRows "time"
}

// OnlyNonVertex reports whether every record in the row is unpriced, so its
// cost is not a Vertex cost of zero but no Vertex cost at all.
func (r Row) OnlyNonVertex() bool {
	return r.Records > 0 && r.Records == r.NonVertexRecords
}

// add counts one record into the bucket.
func (row *Row) add(r *model.PricedRecord) {
	row.Records++
	row.PromptTokens += r.Usage.Prompt
	row.OutputTokens += r.Usage.Output
	row.ThoughtsTokens += r.Usage.Thoughts
	row.CachedTokens += r.Usage.Cached
	row.ToolPromptTokens += r.Usage.ToolPrompt
	row.TotalTokens += r.Usage.BilledTokens()
	row.CostUSD += r.Cost.ListPriceUSD
	if r.Partial {
		row.PartialRecords++
	}
	if !model.Priced(r.BackendKind) {
		row.NonVertexRecords++
		row.NonVertexTokens += r.Usage.BilledTokens()
	}
	if !r.Timestamp.IsZero() {
		if row.first.IsZero() || r.Timestamp.Before(row.first) {
			row.first = r.Timestamp
		}
		if r.Timestamp.After(row.last) {
			row.last = r.Timestamp
		}
	}
}

// stampBounds writes the bounds in their JSON form, once every record is in.
func (row *Row) stampBounds(loc *time.Location) {
	row.FirstRecord, row.LastRecord = stamp(row.first, loc), stamp(row.last, loc)
}

// stamp formats a bound for the JSON contract: whole seconds, in loc.
func stamp(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	return t.In(loc).Truncate(time.Second).Format(time.RFC3339)
}

// Aggregate groups priced records by the given dimensions and sums tokens
// and cost. The composite key joins each dimension's value with "|". Rows are
// returned sorted by key. Pure: it takes already-priced records. Passing no
// dimensions groups by day. Time dimensions are bucketed in loc.
func Aggregate(recs []model.PricedRecord, dims []Dimension, loc *time.Location) ([]Row, error) {
	if len(dims) == 0 {
		dims = []Dimension{ByDay}
	}
	byKey := make(map[string]*Row)
	for i := range recs {
		r := &recs[i]
		key := keyFor(r, dims, loc)
		row := byKey[key]
		if row == nil {
			row = &Row{Key: key}
			byKey[key] = row
		}
		row.add(r)
	}

	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]Row, 0, len(keys))
	for _, k := range keys {
		byKey[k].stampBounds(loc)
		out = append(out, *byKey[k])
	}
	return out, nil
}

func keyFor(r *model.PricedRecord, dims []Dimension, loc *time.Location) string {
	return strings.Join(valuesFor(r, dims, loc), "|")
}

func valuesFor(r *model.PricedRecord, dims []Dimension, loc *time.Location) []string {
	parts := make([]string, len(dims))
	for i, d := range dims {
		parts[i] = dimValue(r, d, loc)
	}
	return parts
}

// Group is a bucket that keeps the value of each dimension apart. Row.Key joins
// them with "|", which a project path may hold itself: there two buckets can
// share one key, and no reader can split it again.
type Group struct {
	Values []string // one per dimension, in the order asked for
	Row
}

// GroupBy is Aggregate with the dimension values kept apart, ordered by them.
func GroupBy(recs []model.PricedRecord, dims []Dimension, loc *time.Location) []Group {
	byValues := map[string]*Group{}
	for i := range recs {
		values := valuesFor(&recs[i], dims, loc)
		id := strings.Join(values, "\x00") // no path, id or model name holds a NUL
		g := byValues[id]
		if g == nil {
			g = &Group{Values: values, Row: Row{Key: strings.Join(values, "|")}}
			byValues[id] = g
		}
		g.add(&recs[i])
	}
	out := make([]Group, 0, len(byValues))
	for _, g := range byValues {
		g.stampBounds(loc)
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return slices.Compare(out[i].Values, out[j].Values) < 0 })
	return out
}

// SortGroups orders groups in place as SortRows orders rows. Groups with the
// same metric are ordered by their values, so the order is always the same.
func SortGroups(groups []Group, by string) error {
	before, err := sortsBefore(by)
	if err != nil {
		return err
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := &groups[i], &groups[j]
		if before != nil {
			if before(&a.Row, &b.Row) {
				return true
			}
			if before(&b.Row, &a.Row) {
				return false
			}
		}
		return slices.Compare(a.Values, b.Values) < 0
	})
	return nil
}

func dimValue(r *model.PricedRecord, d Dimension, loc *time.Location) string {
	if key, ok := timeKeyer(d, loc); ok {
		if r.Timestamp.IsZero() {
			return "unknown"
		}
		return key(r.Timestamp)
	}
	switch d {
	case BySession:
		return orUnknown(r.SessionID)
	case ByProject:
		return orUnknown(r.Project)
	case ByModel:
		return orUnknown(r.Model)
	case BySource:
		return orUnknown(string(r.Source))
	case ByRuntime:
		if r.Runtime == "" {
			return model.RuntimeGemAgent
		}
		return r.Runtime
	case ByBackend:
		if r.Backend == "" {
			return noBackend
		}
		return r.Backend
	case ByBackendKind:
		if r.BackendKind == "" {
			return model.KindVertex
		}
		return r.BackendKind
	default:
		return "unknown"
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// ParseDimensions maps a comma-separated flag value to Dimensions,
// validating each. Unknown names return an error naming the offender.
func ParseDimensions(csv string) ([]Dimension, error) {
	if strings.TrimSpace(csv) == "" {
		return []Dimension{ByDay}, nil
	}
	valid := map[string]Dimension{
		"hour": ByHour, "day": ByDay, "week": ByWeek, "month": ByMonth,
		"session": BySession, "project": ByProject,
		"model": ByModel, "source": BySource,
		"runtime": ByRuntime, "backend": ByBackend, "backend_kind": ByBackendKind,
	}
	var dims []Dimension
	for _, part := range strings.Split(csv, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		d, ok := valid[part]
		if !ok {
			return nil, fmt.Errorf("unknown group-by dimension: %s (want %s)", part, DimensionValues)
		}
		dims = append(dims, d)
	}
	if len(dims) == 0 {
		dims = []Dimension{ByDay}
	}
	return dims, nil
}

// IsTimeDimension reports whether d buckets by time (and so has a
// well-defined contiguous ordering that DenseTimeRows can fill).
func IsTimeDimension(d Dimension) bool {
	_, ok := timeKeyer(d, time.UTC)
	return ok
}

// timeKeyer returns the key formatter for a time dimension, bucketed in loc.
func timeKeyer(d Dimension, loc *time.Location) (key func(time.Time) string, ok bool) {
	switch d {
	case ByHour:
		return func(t time.Time) string { return t.In(loc).Format("2006-01-02 15h") }, true
	case ByDay:
		return func(t time.Time) string { return t.In(loc).Format("2006-01-02") }, true
	case ByWeek:
		return func(t time.Time) string { y, w := t.In(loc).ISOWeek(); return fmt.Sprintf("%04d-W%02d", y, w) }, true
	case ByMonth:
		return func(t time.Time) string { return t.In(loc).Format("2006-01") }, true
	}
	return nil, false
}

// DenseTimeRows fills the gaps in a single-time-dimension roll-up so the
// series is contiguous: every bucket between start and end (inclusive) is
// present in loc, missing ones as zero rows. Existing rows are preserved
// unchanged, and out-of-range keys already present (e.g. "unknown") are kept.
// The result is sorted by key. For a non-time dimension, or when end is
// before start, rows are returned unchanged.
func DenseTimeRows(rows []Row, dim Dimension, start, end time.Time, loc *time.Location) []Row {
	key, ok := timeKeyer(dim, loc)
	if !ok || end.Before(start) {
		return rows
	}

	have := make(map[string]Row, len(rows))
	for _, r := range rows {
		have[r.Key] = r
	}

	s := start.In(loc)
	var cur time.Time
	var advance func(time.Time) time.Time
	if dim == ByHour {
		cur = time.Date(s.Year(), s.Month(), s.Day(), s.Hour(), 0, 0, 0, loc)
		advance = func(t time.Time) time.Time { return t.Add(time.Hour) }
	} else {
		day := func(t time.Time, n int) time.Time { return calendar.DayStart(t.Year(), t.Month(), t.Day()+n, loc) }
		cur = day(s, 0)
		advance = func(t time.Time) time.Time { return day(t, 1) }
	}

	seen := make(map[string]bool)
	order := make([]string, 0, len(rows))
	add := func(t time.Time) {
		if k := key(t); !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
	}
	for ; !cur.After(end); cur = advance(cur) {
		add(cur)
	}
	// Where the clocks change by half an hour the steps fall off the hour, and
	// the last one can land past an end that lies early in its bucket.
	add(end)
	for _, r := range rows {
		if !seen[r.Key] {
			seen[r.Key] = true
			order = append(order, r.Key)
		}
	}
	sort.Strings(order)

	out := make([]Row, 0, len(order))
	for _, k := range order {
		if r, ok := have[k]; ok {
			out = append(out, r)
		} else {
			out = append(out, Row{Key: k})
		}
	}
	return out
}

// SortValues lists the accepted SortRows keys, for flag help and errors.
const SortValues = "key|time|cost|prompt|output|thoughts|cached|tokens|records"

// SortRows orders rows in place. "key" (default) sorts ascending by key;
// "time" sorts ascending by each row's first record (rows without a
// timestamp last, ties by key) — the chronological order `sessions` needs
// now that a session id no longer sorts by start time; a metric name sorts
// descending so the biggest contributors come first. "time" is not for a
// DenseTimeRows series: its filler rows have no record and would sink to
// the end (see SortConflictsWithDense).
func SortRows(rows []Row, by string) error {
	before, err := sortsBefore(by)
	if err != nil {
		return err
	}
	if before == nil {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Key < rows[j].Key })
		return nil
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := &rows[i], &rows[j]
		if by == "time" && !before(a, b) && !before(b, a) {
			return a.Key < b.Key
		}
		return before(a, b)
	})
	return nil
}

// sortsBefore returns the "comes first" test of a sort, nil for the key order.
func sortsBefore(by string) (func(a, b *Row) bool, error) {
	switch by {
	case "", "key":
		return nil, nil
	case "time":
		return func(a, b *Row) bool {
			if a.first.IsZero() || b.first.IsZero() {
				return !a.first.IsZero() // a row without a timestamp comes last
			}
			return a.first.Before(b.first)
		}, nil
	case "cost":
		return func(a, b *Row) bool { return a.CostUSD > b.CostUSD }, nil
	case "prompt":
		return func(a, b *Row) bool { return a.PromptTokens > b.PromptTokens }, nil
	case "output":
		return func(a, b *Row) bool { return a.OutputTokens > b.OutputTokens }, nil
	case "thoughts":
		return func(a, b *Row) bool { return a.ThoughtsTokens > b.ThoughtsTokens }, nil
	case "cached":
		return func(a, b *Row) bool { return a.CachedTokens > b.CachedTokens }, nil
	case "tokens":
		return func(a, b *Row) bool { return a.TotalTokens > b.TotalTokens }, nil
	case "records":
		return func(a, b *Row) bool { return a.Records > b.Records }, nil
	default:
		return nil, fmt.Errorf("unknown --sort %q (want %s)", by, SortValues)
	}
}

// SortConflictsWithDense reports the one sort that a dense time series
// cannot take: "time" would order the zero-filled gap rows after every real
// one. A time series is already chronological by key.
func SortConflictsWithDense(by string, dense bool) error {
	if dense && by == "time" {
		return fmt.Errorf("--sort time cannot be combined with --dense (filler rows have no record); a time series is chronological by key already")
	}
	return nil
}

// Summary is a period-level roll-up used by `report --summary`. Part of the
// GUI's JSON contract.
type Summary struct {
	FirstDay         string  `json:"first_day"`
	LastDay          string  `json:"last_day"`
	ActiveDays       int     `json:"active_days"`
	Records          int     `json:"records"`
	PromptTokens     int64   `json:"prompt_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	ThoughtsTokens   int64   `json:"thoughts_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	ToolPromptTokens int64   `json:"tool_prompt_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	TotalUSD         float64 `json:"total_usd"`
	DailyAvgUSD      float64 `json:"daily_avg_usd"`
	PeakDay          string  `json:"peak_day"`
	PeakUSD          float64 `json:"peak_usd"`
	Projection30USD  float64 `json:"projection_30d_usd"`

	// UnpricedRecords counts the records in the period that carry tokens on a
	// billable model yet are stored at $0 — the trace a model leaves when it is
	// absent from the rate table at ingest time, or has been priced since but
	// not yet `reprice`d. UnpricedModels breaks the count down by model id.
	// Derived from the stored rows alone, with no rate table, so they are
	// correct for any config. The map is never nil (an empty object in JSON).
	UnpricedRecords int            `json:"unpriced_records"`
	UnpricedModels  map[string]int `json:"unpriced_models"`

	// Excluded is what the scope left out, per kind; {} when nothing was.
	// LocationAssumedRecords counts the in-scope Vertex calls whose region
	// the transcript did not say and that were priced as global. Both are
	// written always (ADR-0002 decisions 5, 6 and 7).
	Excluded               map[string]KindCount `json:"excluded"`
	LocationAssumedRecords int                  `json:"location_assumed_records"`

	// PartialRecords counts records from pre-ADR-0057 transcripts (see
	// Row.PartialRecords); ChecksumMismatches counts records whose buckets do
	// not add up to the API's total — a sign of a transcript this build
	// misreads, worth a `verify`.
	PartialRecords     int `json:"partial_records"`
	ChecksumMismatches int `json:"checksum_mismatches"`
}

// Unpriced reports whether a stored record is a $0 call that should have cost
// something: it carries tokens, its model is billable, and its cost is zero.
func Unpriced(r model.PricedRecord) bool {
	return model.Priced(r.BackendKind) && model.Billable(r.Model) && r.Cost.ListPriceUSD == 0 && r.Usage.HasTokens()
}

// Summarize computes period statistics from the records a scope counts (recs)
// and reports what it left out (out) by kind. Totals include every in-scope
// record; day-based metrics (active days, peak, projection) ignore
// records with no timestamp. Days are bucketed in loc. The 30-day projection
// is the average cost per active day × 30.
func Summarize(recs, out []model.PricedRecord, loc *time.Location) Summary {
	dayRows, _ := Aggregate(recs, []Dimension{ByDay}, loc)
	s := Summary{UnpricedModels: map[string]int{}, Excluded: Excluded(out)}
	for _, r := range recs {
		if r.LocationAssumed {
			s.LocationAssumedRecords++
		}
		if Unpriced(r) {
			s.UnpricedRecords++
			s.UnpricedModels[r.Model]++
		}
		if !r.Usage.ChecksumOK() {
			s.ChecksumMismatches++
		}
	}
	for _, r := range dayRows {
		s.Records += r.Records
		s.PromptTokens += r.PromptTokens
		s.OutputTokens += r.OutputTokens
		s.ThoughtsTokens += r.ThoughtsTokens
		s.CachedTokens += r.CachedTokens
		s.ToolPromptTokens += r.ToolPromptTokens
		s.TotalTokens += r.TotalTokens
		s.TotalUSD += r.CostUSD
		s.PartialRecords += r.PartialRecords
		if r.Key == "unknown" {
			continue
		}
		s.ActiveDays++
		if s.FirstDay == "" || r.Key < s.FirstDay {
			s.FirstDay = r.Key
		}
		if r.Key > s.LastDay {
			s.LastDay = r.Key
		}
		if r.CostUSD > s.PeakUSD {
			s.PeakUSD = r.CostUSD
			s.PeakDay = r.Key
		}
	}
	if s.ActiveDays > 0 {
		s.DailyAvgUSD = s.TotalUSD / float64(s.ActiveDays)
		s.Projection30USD = s.DailyAvgUSD * 30
	}
	return s
}
