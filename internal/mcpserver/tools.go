package mcpserver

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/gem-usage-lens/core/aggregate"
	"github.com/nlink-jp/gem-usage-lens/core/budget"
	"github.com/nlink-jp/gem-usage-lens/core/config"
	"github.com/nlink-jp/gem-usage-lens/core/model"
	"github.com/nlink-jp/gem-usage-lens/core/query"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// usageMarkdown is the manual get_usage returns. usage_test.go holds it to the
// tools, the argument names and the error codes.
//
//go:embed usage.md
var usageMarkdown string

// instructions is what a client reads when it opens the server.
const instructions = "gem-usage-lens reports the token usage and cost of gem-agent and nagent on this machine, from a local store another program fills. " +
	"get_summary totals a period, get_report breaks it down by day, project, model, call source or session, and get_budget says where this month's budget stands. " +
	"Costs are Vertex AI list-price equivalents, not a bill, and cover Vertex calls only: excluded names what was left out. Read data.note when it is there: recent usage may be missing. " +
	"get_usage returns the manual, not the usage."

const (
	defaultLimit = 50
	maxLimit     = 200
)

var (
	dimensions = strings.Split(aggregate.DimensionValues, "|")
	sorts      = strings.Split(aggregate.SortValues, "|")
	scopes     = strings.Split(aggregate.ScopeValues, "|")
)

// readOnly marks a tool that changes nothing and reaches nothing outside this
// machine.
var readOnly = json.RawMessage(`{"readOnlyHint":true,"openWorldHint":false}`)

type props map[string]any

// tool builds a definition. The schema is closed here, once for every tool.
func tool(name, description string, p props) mcptool.Tool {
	schema, err := json.Marshal(map[string]any{"type": "object", "properties": p, "additionalProperties": false})
	if err != nil {
		panic(err) // literals only
	}
	return mcptool.Tool{Name: name, Description: description, InputSchema: schema, Annotations: readOnly}
}

func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func oneOf(values []string, def, description string) map[string]any {
	m := map[string]any{"type": "string", "enum": values, "description": description}
	if def != "" {
		m["default"] = def
	}
	return m
}

// with adds q to a copy of p.
func (p props) with(q props) props {
	out := props{}
	for _, m := range []props{p, q} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// --- get_usage ---

func (s *service) addUsage(ms *mcptool.Server) error {
	return mcptool.AddNoArgs(ms, tool("get_usage",
		"Return this server's manual (markdown) — not the token usage, which is get_summary. "+
			"The manual covers every argument and answer, how to page, how to judge how fresh the data is, and the error table.",
		props{}),
		func(context.Context) (any, error) { return mcptool.Text(usageMarkdown), nil })
}

// --- the range and filters get_summary and get_report share ---

type selection struct {
	Since       string `json:"since"`
	Until       string `json:"until"`
	TZ          string `json:"tz"`
	Source      string `json:"source"`
	Model       string `json:"model"`
	Project     string `json:"project"`
	BackendKind string `json:"backend_kind"`
}

func selectionProps(sinceDefault string) props {
	since := str("Start of the period: today, month (the 1st of this month), Nd (N days back from now, e.g. 7d), YYYY-MM-DD, YYYY-MM-DDTHH:MM, RFC 3339, or all for everything stored. Default " + sinceDefault + ".")
	since["default"] = sinceDefault
	return props{
		"since":        since,
		"until":        str("End of the period, included, in the same forms except all. A bare date, today and month run to their end. Default: now."),
		"tz":           str("Timezone of the dates and of the hour, day, week and month buckets: local (default), utc, or an IANA name such as Asia/Tokyo."),
		"source":       str("Keep only this call source, matched exactly: main (the agent's own turns), risk, compact, web_search, ... Break a report down by source to see which there are."),
		"model":        str("Keep only models whose id contains this, e.g. flash."),
		"project":      str("Keep only projects whose path contains this."),
		"backend_kind": oneOf(scopes, string(aggregate.ScopeVertex), "Which calls to count: vertex is what the Vertex bill covers, openai is calls to an OpenAI-compatible (usually local) server, which have no cost."),
	}
}

// period is a selection read against the clock: both ends are known, so an
// answer can name them and a next page can ask for the same ones.
type period struct {
	rng    query.Range // Since 0 = everything
	filter query.Filter
	loc    *time.Location
	now    time.Time
}

func (s *service) period(a selection, sinceDefault string) (period, error) {
	p := period{now: s.now()}
	var err error
	if p.loc, err = query.ParseTZ(a.TZ); err != nil {
		return p, invalid("tz", "%v", err)
	}
	if a.BackendKind != "" && !slices.Contains(scopes, a.BackendKind) {
		return p, invalid("backend_kind", "backend_kind is %q; it must be one of %s", a.BackendKind, strings.Join(scopes, ", "))
	}
	if p.filter.Scope, err = aggregate.ParseScope(a.BackendKind); err != nil {
		return p, invalid("backend_kind", "%v", err)
	}
	p.filter.Source, p.filter.Model, p.filter.Project = model.Source(a.Source), a.Model, a.Project

	since := strings.TrimSpace(a.Since)
	if since == "" {
		since = sinceDefault
	}
	if since != "all" {
		if p.rng.Since, err = query.ParseInstant(since, p.loc, p.now); err != nil {
			return p, invalid("since", "%v", err)
		}
		if p.rng.Since > p.now.Unix() {
			return p, invalid("since", "since %q is in the future", since)
		}
		p.rng.Since = max(p.rng.Since, 0) // before 1970 is before every record
	}
	if p.rng.Until, err = query.ParseEnd(a.Until, p.loc, p.now); err != nil {
		return p, invalid("until", "%v", err)
	}
	if strings.TrimSpace(a.Until) == "" {
		p.rng.Until = p.now.Unix()
	}
	if p.rng.Until < max(p.rng.Since, 1) {
		return p, invalid("until", "until %q is before since %q", a.Until, since)
	}
	return p, nil
}

// span is the period as an answer names it. since is null for everything.
type span struct {
	Since *string `json:"since"`
	Until *string `json:"until"`
	TZ    string  `json:"tz"`
}

func (p period) span(r query.Range) span {
	out := span{TZ: p.loc.String(), Until: stamp(time.Unix(r.Until, 0), p.loc)}
	if r.Since > 0 {
		out.Since = stamp(time.Unix(r.Since, 0), p.loc)
	}
	return out
}

// --- get_summary ---

type summaryArgs struct {
	selection
	ComparePrevious bool `json:"compare_previous"`
}

type summaryAnswer struct {
	span
	aggregate.Summary
	Previous  *previous `json:"previous,omitempty"`
	CostBasis string    `json:"cost_basis"`
	Data      data      `json:"data"`
}

// previous is the equally long period before the one asked for.
type previous struct {
	Since *string `json:"since"`
	Until *string `json:"until"`
	query.Totals
}

func (s *service) addSummary(ms *mcptool.Server) error {
	return mcptool.Add(ms, tool("get_summary",
		"Total token usage and cost of gem-agent and nagent on this machine over a period (default: today): records, prompt, output, thoughts and cached tokens, cost, daily average, peak day, 30-day projection, and records no price was known for. "+
			"The cost is a Vertex AI list-price equivalent, not a bill, and calls outside Vertex are counted in excluded only. compare_previous adds the equally long period before it.",
		selectionProps("today").with(props{
			"compare_previous": map[string]any{"type": "boolean", "default": false, "description": "Also total the equally long period right before this one. Not with since: all."},
		})), s.summary)
}

func (s *service) summary(ctx context.Context, a summaryArgs) (any, error) {
	p, err := s.period(a.selection, "today")
	if err != nil {
		return nil, err
	}
	if a.ComparePrevious && p.rng.Since == 0 {
		return nil, invalid("compare_previous", "compare_previous needs a period with a start; since is all")
	}
	var cur, prev query.Selection
	before := p.rng.Previous(p.now)
	d, err := s.view(ctx, p.now, p.loc, func(r store.Reader) (err error) {
		if cur, err = query.Load(r, p.rng, p.filter); err != nil || !a.ComparePrevious {
			return err
		}
		prev, err = query.Load(r, before, p.filter)
		return err
	})
	if err != nil {
		return nil, err
	}
	sum := aggregate.Summarize(cur.In, cur.Out, p.loc)
	for _, v := range []*float64{&sum.TotalUSD, &sum.DailyAvgUSD, &sum.PeakUSD, &sum.Projection30USD} {
		*v = usd(*v)
	}
	out := summaryAnswer{span: p.span(p.rng), Summary: sum, CostBasis: costBasis, Data: d}
	if a.ComparePrevious {
		t, sp := query.Sum(prev), p.span(before)
		t.CostUSD = usd(t.CostUSD)
		out.Previous = &previous{Since: sp.Since, Until: sp.Until, Totals: t}
	}
	return answer(out, "Narrow the period or add a filter.")
}

// --- get_report ---

type reportArgs struct {
	selection
	GroupBy []string `json:"group_by"`
	Sort    string   `json:"sort"`
	Limit   *int     `json:"limit"`
	Offset  int      `json:"offset"`
}

// amounts is what a row and the totals count.
type amounts struct {
	Records          int     `json:"records"`
	PromptTokens     int64   `json:"prompt_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	ThoughtsTokens   int64   `json:"thoughts_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	ToolPromptTokens int64   `json:"tool_prompt_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	PartialRecords   int     `json:"partial_records"`
	NonVertexRecords int     `json:"non_vertex_records"`
	NonVertexTokens  int64   `json:"non_vertex_tokens"`
}

type reportRow struct {
	Keys map[string]string `json:"keys"`
	amounts
	FirstRecord *string `json:"first_record"` // null when no record has a time
	LastRecord  *string `json:"last_record"`
}

type reportAnswer struct {
	span
	GroupBy    []string    `json:"group_by"`
	Sort       string      `json:"sort"`
	Rows       []reportRow `json:"rows"`
	TotalRows  int         `json:"total_rows"`
	Offset     int         `json:"offset"`
	NextOffset *int        `json:"next_offset,omitempty"`
	RowsID     string      `json:"rows_id"`
	Totals     amounts     `json:"totals"`
	// Excluded is what backend_kind left out of the period, per kind.
	Excluded  map[string]aggregate.KindCount `json:"excluded"`
	CostBasis string                         `json:"cost_basis"`
	Data      data                           `json:"data"`
}

func (s *service) addReport(ms *mcptool.Server) error {
	return mcptool.Add(ms, tool("get_report",
		"Break the token usage and cost of gem-agent and nagent down by time, project, model, session, call source, runtime or backend over a period (default: the last 7 days, by day). "+
			"Rows come a page at a time, with totals over all of them. For the next page pass back the since, until and tz of the first answer with next_offset, and compare rows_id. "+
			"The cost is a Vertex AI list-price equivalent, not a bill, and calls outside Vertex are counted in excluded only unless backend_kind says otherwise.",
		selectionProps("7d").with(props{
			"group_by": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": dimensions}, "minItems": 1, "uniqueItems": true, "default": []string{"day"},
				"description": "What a row stands for: one or more dimensions, each once. A row carries the value of each in keys."},
			"sort":   oneOf(sorts, "", "key is ascending and time puts the oldest first record first; the rest put the largest first. Default: key when the first group_by is a time, cost otherwise."),
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": maxLimit, "default": defaultLimit, "description": "Rows per page."},
			"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0, "description": "Index of the first row to return; pass next_offset to go on."},
		})), s.report)
}

func (s *service) report(ctx context.Context, a reportArgs) (any, error) {
	p, err := s.period(a.selection, "7d")
	if err != nil {
		return nil, err
	}
	dims, names, err := groupBy(a.GroupBy)
	if err != nil {
		return nil, err
	}
	by := a.Sort
	if by == "" {
		by = "cost"
		if aggregate.IsTimeDimension(dims[0]) {
			by = "key"
		}
	}
	if !slices.Contains(sorts, by) {
		return nil, invalid("sort", "sort is %q; it must be one of %s", by, strings.Join(sorts, ", "))
	}
	limit := defaultLimit
	if a.Limit != nil {
		limit = *a.Limit
	}
	if limit < 1 || limit > maxLimit {
		return nil, invalid("limit", "limit is %d; it must be 1 to %d", limit, maxLimit)
	}
	if a.Offset < 0 {
		return nil, invalid("offset", "offset is %d; it must be 0 or more", a.Offset)
	}

	var sel query.Selection
	d, err := s.view(ctx, p.now, p.loc, func(r store.Reader) (err error) {
		sel, err = query.Load(r, p.rng, p.filter)
		return err
	})
	if err != nil {
		return nil, err
	}
	groups := aggregate.GroupBy(sel.In, dims, p.loc)
	if err := aggregate.SortGroups(groups, by); err != nil {
		return nil, err
	}
	rows := make([]reportRow, len(groups))
	var totals amounts
	for i, g := range groups {
		rows[i] = reportRow{Keys: make(map[string]string, len(names)), amounts: amountsOf(g.Row), FirstRecord: known(g.FirstRecord), LastRecord: known(g.LastRecord)}
		for j, n := range names {
			rows[i].Keys[n] = g.Values[j]
		}
		totals.add(g.Row)
	}
	totals.CostUSD = usd(totals.CostUSD)
	id, err := rowsID(rows)
	if err != nil {
		return nil, err
	}
	out := reportAnswer{
		span: p.span(p.rng), GroupBy: names, Sort: by, Rows: []reportRow{},
		TotalRows: len(rows), Offset: a.Offset, RowsID: id, Totals: totals,
		Excluded: aggregate.Excluded(sel.Out), CostBasis: costBasis, Data: d,
	}
	if a.Offset < len(rows) {
		end := min(a.Offset+limit, len(rows))
		out.Rows = rows[a.Offset:end]
		if end < len(rows) {
			out.NextOffset = &end
		}
	}
	return answer(out, "Pass a smaller limit, or narrow the period.")
}

// groupBy reads the dimensions, each at most once; none asked for means day.
func groupBy(asked []string) ([]aggregate.Dimension, []string, error) {
	if asked == nil {
		asked = []string{"day"}
	}
	if len(asked) == 0 {
		return nil, nil, invalid("group_by", "group_by is empty; name at least one of %s", strings.Join(dimensions, ", "))
	}
	dims := make([]aggregate.Dimension, 0, len(asked))
	for i, n := range asked {
		if !slices.Contains(dimensions, n) {
			return nil, nil, invalid("group_by", "group_by holds %q; it must be one of %s", n, strings.Join(dimensions, ", "))
		}
		if slices.Contains(asked[:i], n) {
			return nil, nil, invalid("group_by", "group_by holds %q twice", n)
		}
		dims = append(dims, aggregate.Dimension(n))
	}
	return dims, asked, nil
}

// known turns the aggregate's "" for "no time" into null.
func known(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func amountsOf(r aggregate.Row) amounts {
	return amounts{Records: r.Records, PromptTokens: r.PromptTokens, OutputTokens: r.OutputTokens, ThoughtsTokens: r.ThoughtsTokens,
		CachedTokens: r.CachedTokens, ToolPromptTokens: r.ToolPromptTokens, TotalTokens: r.TotalTokens, CostUSD: usd(r.CostUSD),
		PartialRecords: r.PartialRecords, NonVertexRecords: r.NonVertexRecords, NonVertexTokens: r.NonVertexTokens}
}

func (a *amounts) add(r aggregate.Row) {
	a.Records += r.Records
	a.PromptTokens += r.PromptTokens
	a.OutputTokens += r.OutputTokens
	a.ThoughtsTokens += r.ThoughtsTokens
	a.CachedTokens += r.CachedTokens
	a.ToolPromptTokens += r.ToolPromptTokens
	a.TotalTokens += r.TotalTokens
	a.CostUSD += r.CostUSD
	a.PartialRecords += r.PartialRecords
	a.NonVertexRecords += r.NonVertexRecords
	a.NonVertexTokens += r.NonVertexTokens
}

// rowsID names the ordered rows a page was cut from. Two pages with the same
// one come from the same list; a different one means a row may be missing or
// repeated between them.
func rowsID(rows []reportRow) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(rows); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

// --- get_budget ---

type budgetArgs struct {
	LimitUSD    *float64 `json:"limit_usd"`
	LimitTokens *float64 `json:"limit_tokens"`
	TZ          string   `json:"tz"`
}

type budgetAnswer struct {
	budget.Status
	TZ        string `json:"tz"`
	Hint      string `json:"hint,omitempty"`
	CostBasis string `json:"cost_basis"`
	Data      data   `json:"data"`
}

const noBudgetHint = "No budget is set where this server can see one. A budget entered in gem-usage-lens-gui is kept by that app and is not visible here. " +
	"Ask the user for the amount and pass limit_usd or limit_tokens, or the user sets monthly_usd or monthly_tokens under [budget] in config.toml."

func (s *service) addBudget(ms *mcptool.Server) error {
	limit := func(of string) map[string]any {
		return map[string]any{"type": "number", "exclusiveMinimum": 0, "description": "Monthly limit in " + of + ", in place of the one in config.toml."}
	}
	return mcptool.Add(ms, tool("get_budget",
		"Say where this calendar month's budget for gem-agent and nagent stands: used, remaining, percent, state (normal, warning, critical, or unset), and a forecast of the month's end at the pace so far. "+
			"It covers Vertex calls at list price and is not the bill. Without a limit it still answers what was used, with a hint on where a limit can come from.",
		props{
			"limit_usd":    limit("US dollars"),
			"limit_tokens": limit("tokens as Vertex counts them in total (prompt, tool prompt, output and thoughts)"),
			"tz":           str("Timezone the month is measured in: local (default), utc, or an IANA name such as Asia/Tokyo."),
		}), s.budget)
}

func (s *service) budget(ctx context.Context, a budgetArgs) (any, error) {
	loc, err := query.ParseTZ(a.TZ)
	if err != nil {
		return nil, invalid("tz", "%v", err)
	}
	for _, l := range []struct {
		name string
		v    *float64
	}{{"limit_usd", a.LimitUSD}, {"limit_tokens", a.LimitTokens}} {
		if l.v != nil && *l.v <= 0 {
			return nil, invalid(l.name, "%s is %g; it must be over 0", l.name, *l.v)
		}
	}
	// Read on every call, so that a limit set while the server runs counts.
	cfg, path, _, err := config.Load("")
	if err != nil {
		return nil, mcptool.Errorf(CodeConfigInvalid, "%v", err)
	}
	lim := cfg.BudgetLimits(budget.DefaultLimits())
	if lim.WarnPercent > lim.CriticalPercent {
		return nil, mcptool.Errorf(CodeConfigInvalid, "invalid config %s: [budget] warn_percent (%g) must not exceed critical_percent (%g)", path, lim.WarnPercent, lim.CriticalPercent)
	}
	if a.LimitUSD != nil {
		lim.USD = *a.LimitUSD
	}
	if a.LimitTokens != nil {
		lim.Tokens = *a.LimitTokens
	}

	now := s.now().In(loc)
	var st budget.Status
	d, err := s.view(ctx, now, loc, func(r store.Reader) (err error) {
		st, err = query.Budget(r, lim, loc, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, v := range []*float64{&st.Cost.Limit, &st.Cost.Used, &st.Cost.Remaining} {
		*v = usd(*v)
	}
	if f := st.Cost.Forecast; f != nil {
		f.Projected = usd(f.Projected)
	}
	out := budgetAnswer{Status: st, TZ: loc.String(), CostBasis: costBasis, Data: d}
	if lim.USD <= 0 && lim.Tokens <= 0 {
		out.Hint = noBudgetHint
	}
	return answer(out, "")
}
