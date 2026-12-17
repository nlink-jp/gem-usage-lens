package query

import (
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/aggregate"
	"github.com/nlink-jp/gem-usage-lens/core/budget"
	"github.com/nlink-jp/gem-usage-lens/core/model"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// fakeRecords answers every query with the same records and keeps the filter.
type fakeRecords struct {
	recs []model.PricedRecord
	got  store.Filter
}

func (f *fakeRecords) Query(q store.Filter) ([]model.PricedRecord, error) {
	f.got = q
	return f.recs, nil
}

func rec(key, mdl, project, kind string, cost float64) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{Key: key, Model: mdl, Project: project, BackendKind: kind, Usage: model.Usage{Prompt: 10, Output: 5, Total: 15}},
		Cost:        model.Cost{ListPriceUSD: cost},
	}
}

func TestLoad_AppliesEveryFilterAndNamesWhatTheScopeLeftOut(t *testing.T) {
	st := &fakeRecords{recs: []model.PricedRecord{
		rec("keep", "gemini-3.7-flash", "/work/alpha", model.KindVertex, 1),
		rec("local", "flash-local", "/work/alpha", model.KindOpenAI, 0),
		rec("model", "gemini-3.7-pro", "/work/alpha", model.KindVertex, 1),
		rec("project", "gemini-3.7-flash", "/work/beta", model.KindOpenAI, 0),
	}}
	got, err := Load(st, Range{Since: 1, Until: 9}, Filter{Source: model.SourceMain, Model: "flash", Project: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.In) != 1 || got.In[0].Key != "keep" {
		t.Errorf("in = %+v, want only the record every filter keeps", got.In)
	}
	if len(got.Out) != 1 || got.Out[0].Key != "local" {
		t.Errorf("out = %+v, want only what the scope left out, not the other filters", got.Out)
	}
	if want := (store.Filter{Since: 1, Until: 9, Source: model.SourceMain}); st.got != want {
		t.Errorf("store filter = %+v, want %+v", st.got, want)
	}
	if all, _ := Load(st, Range{}, Filter{Scope: aggregate.ScopeAll}); len(all.In) != 4 || len(all.Out) != 0 {
		t.Errorf("no filter kept %d, left %d", len(all.In), len(all.Out))
	}
	if sum := Sum(got); sum.Records != 1 || sum.CostUSD != 1 || sum.Excluded[model.KindOpenAI] != (aggregate.KindCount{Records: 1, Tokens: 15}) {
		t.Errorf("sum = %+v", sum)
	}
}

// The budget asks for the month of the zone, counts Vertex only and says what
// it left out.
func TestBudget(t *testing.T) {
	partial := rec("p", "m", "/p", model.KindVertex, 2)
	partial.Partial = true
	st := &fakeRecords{recs: []model.PricedRecord{rec("a", "m", "/p", model.KindVertex, 8), partial, rec("l", "m", "/p", model.KindOpenAI, 0)}}
	tokyo := time.FixedZone("JST", 9*3600)
	now := time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC) // already December in JST
	lim := budget.DefaultLimits()
	lim.USD = 100
	s, err := Budget(st, lim, tokyo, now)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, tokyo)
	if st.got.Since != start.Unix() || st.got.Until != start.AddDate(0, 1, 0).Unix()-1 {
		t.Errorf("asked for %+v, want December in JST", st.got)
	}
	if s.Cost.Used != 10 || s.Cost.Percent != 10 || s.Tokens.Used != 30 || s.PartialRecords != 1 || s.Excluded[model.KindOpenAI].Records != 1 {
		t.Errorf("status = %+v", s)
	}
}
