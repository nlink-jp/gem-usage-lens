package cmd

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// The query includes both ends, so the two periods of --compare must not share
// the boundary second, and must be equally long.
func TestCompare_PeriodsDoNotShareTheBoundary(t *testing.T) {
	newEnv(t)
	start := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	st, _, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	var recs []model.PricedRecord
	for _, r := range []struct {
		key  string
		at   time.Time
		cost float64
	}{
		{"before-previous", start.AddDate(0, 0, -1).Add(-time.Second), 1000},
		{"previous-first", start.AddDate(0, 0, -1), 100},
		{"previous-last", start.Add(-time.Second), 10},
		{"current-first", start, 1},
	} {
		rec := scoped(r.key, model.RuntimeGemAgent, "", model.KindVertex, 1, r.cost)
		rec.Timestamp = r.at
		recs = append(recs, rec)
	}
	if _, err := st.Upsert(recs); err != nil {
		t.Fatal(err)
	}
	st.Close()
	out, err := capture(t, func() error {
		return runReport([]string{"--since", "2026-09-10", "--until", "2026-09-10", "--tz", "utc", "--compare", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Current, Previous struct {
			Records int     `json:"records"`
			CostUSD float64 `json:"cost_usd"`
		}
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Current.Records != 1 || got.Current.CostUSD != 1 {
		t.Errorf("current = %+v, want the one record at the boundary", got.Current)
	}
	if got.Previous.Records != 2 || got.Previous.CostUSD != 110 {
		t.Errorf("previous = %+v, want 2 records costing 110", got.Previous)
	}
}
