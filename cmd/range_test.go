package cmd

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/model"
)

// `--since=-5d` used to land five days in the FUTURE and report nothing, with
// exit status 0. A range that cannot be meant is an error.
func TestParseSince_RejectsRangesThatCannotBeMeant(t *testing.T) {
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	for _, s := range []string{"-5d", "-1d", "99999999999d"} {
		if u, err := parseSince(s, time.UTC, now); err == nil {
			t.Errorf("parseSince(%q) = %d (%s), want an error", s, u, time.Unix(u, 0).UTC())
		}
	}
	for _, s := range []string{"0d", "7d", "3650d"} {
		if _, err := parseSince(s, time.UTC, now); err != nil {
			t.Errorf("parseSince(%q): %v", s, err)
		}
	}
}

// "today" as an end is a date, so it includes today: read as its midnight, it
// left out the very day it names, and since today until today was one second.
func TestParseUntil_TodayIncludesToday(t *testing.T) {
	now := time.Date(2026, 9, 15, 20, 30, 0, 0, time.UTC)
	for _, loc := range []*time.Location{time.UTC, time.FixedZone("ahead", 9*3600)} {
		today, err := parseUntil("today", loc, now)
		if err != nil {
			t.Fatal(err)
		}
		date, err := parseUntil(now.In(loc).Format("2006-01-02"), loc, now)
		if err != nil {
			t.Fatal(err)
		}
		if today != date || today < now.Unix() {
			t.Errorf("%s: until today = %d, until that date = %d", loc, today, date)
		}
	}
}

// And "month" as an end is this month, to its last second.
func TestParseUntil_MonthIncludesTheMonth(t *testing.T) {
	now := time.Date(2026, 12, 15, 20, 30, 0, 0, time.UTC)
	got, err := parseUntil("month", time.UTC, now)
	if want := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC).Unix(); err != nil || got != want {
		t.Errorf("until month = %d, %v; want %d", got, err, want)
	}
}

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
