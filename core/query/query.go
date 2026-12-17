// Package query answers questions about the stored usage: which records a range,
// its filters and a scope select, how two periods compare, where the month's
// budget stands. The CLI and the MCP server both ask here, so they cannot give
// two answers to one question. It reads a store and never writes one.
package query

import (
	"strings"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/aggregate"
	"github.com/nlink-jp/gem-usage-lens/core/budget"
	"github.com/nlink-jp/gem-usage-lens/core/model"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// Records is the part of a store that usage totals need.
type Records interface {
	Query(f store.Filter) ([]model.PricedRecord, error)
}

// Filter narrows the records of a range. Zero values mean "all", except Scope,
// whose zero value counts as aggregate.ScopeVertex.
type Filter struct {
	Source  model.Source
	Model   string // substring of the model id
	Project string // substring of the project path
	Scope   aggregate.Scope
}

// Selection is what a filter kept, split by its scope: In is counted, Out is
// what the scope left out and an answer must still name (ADR-0002 decision 5).
type Selection struct {
	In, Out []model.PricedRecord
}

// Load returns the records of r that f keeps, ordered by timestamp.
func Load(st Records, r Range, f Filter) (Selection, error) {
	recs, err := st.Query(store.Filter{Since: r.Since, Until: r.Until, Source: f.Source})
	if err != nil {
		return Selection{}, err
	}
	in, out := aggregate.Partition(apply(recs, f), f.Scope)
	return Selection{In: in, Out: out}, nil
}

// apply narrows records by the filters the store does not apply itself.
func apply(recs []model.PricedRecord, f Filter) []model.PricedRecord {
	if f.Model == "" && f.Project == "" {
		return recs
	}
	out := make([]model.PricedRecord, 0, len(recs))
	for _, r := range recs {
		if f.Model != "" && !strings.Contains(r.Model, f.Model) {
			continue
		}
		if f.Project != "" && !strings.Contains(r.Project, f.Project) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Totals is the sum over a period, as `report --compare` prints it.
type Totals struct {
	Records        int     `json:"records"`
	PromptTokens   int64   `json:"prompt_tokens"`
	OutputTokens   int64   `json:"output_tokens"`
	ThoughtsTokens int64   `json:"thoughts_tokens"`
	CachedTokens   int64   `json:"cached_tokens"`
	CostUSD        float64 `json:"cost_usd"`
	// Excluded is what the scope left out of the period, per kind; {} when
	// nothing was (design §5 item 2).
	Excluded map[string]aggregate.KindCount `json:"excluded"`
}

// Sum totals a selection.
func Sum(s Selection) Totals {
	t := Totals{Excluded: aggregate.Excluded(s.Out)}
	for _, r := range s.In {
		t.Records++
		t.PromptTokens += r.Usage.Prompt
		t.OutputTokens += r.Usage.Output
		t.ThoughtsTokens += r.Usage.Thoughts
		t.CachedTokens += r.Usage.Cached
		t.CostUSD += r.Cost.ListPriceUSD
	}
	return t
}

// Comparison is a period beside the equally long one before it. Its JSON form
// is `report --compare --json`, which the GUI reads.
type Comparison struct {
	Current  Totals `json:"current"`
	Previous Totals `json:"previous"`
}

// Budget resolves limits against what the calendar month containing now, in
// loc, has spent. It watches the Vertex bill, so it always counts the Vertex
// scope (design §2.7): there is no budget over calls Vertex does not bill.
func Budget(st Records, lim budget.Limits, loc *time.Location, now time.Time) (budget.Status, error) {
	w := budget.MonthWindow(now, loc)
	s, err := Load(st, Range{Since: w.Start.Unix(), Until: w.End.Unix() - 1}, Filter{Scope: aggregate.ScopeVertex})
	if err != nil {
		return budget.Status{}, err
	}
	partial := 0
	for i := range s.In {
		if s.In[i].Partial {
			partial++
		}
	}
	status := budget.Build(lim, budget.Consume(s.In), w, now, partial)
	status.Excluded = aggregate.Excluded(s.Out)
	return status, nil
}
