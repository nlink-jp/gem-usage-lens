package pricing

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestDefaultTableAgainstPricingPage(t *testing.T) {
	// The Gemini 4 and Gemini 3 rows of the Vertex AI pricing page, global endpoint, as
	// verified on VerifiedOn — every period of every model. If a sync changes one
	// of these, change the expectation deliberately and bump VerifiedOn.
	// from ("" = the open first period), then input, output, cached input — each
	// as the page prints it, per 1M tokens.
	type period struct {
		from string
		p    [3]float64
	}
	flat := func(in, out, cached float64) []period { return []period{{"", [3]float64{in, out, cached}}} }
	// 4 Carbon and 4 Argon: the starred $2 / $10 row "through November 30,
	// 2026", then the row "Starting December 1, 2026" — from midnight US Pacific.
	promoThenList := []period{
		{"", [3]float64{2.00, 10.00, 0.10}},
		{"2026-12-01T00:00:00-08:00", [3]float64{4.00, 20.00, 0.20}},
	}
	want := map[string][]period{
		"gemini-4-neon":          flat(3.00, 15.00, 0.15),
		"gemini-4-hydrogen":      flat(1.50, 7.50, 0.075),
		"gemini-helium":          flat(1.50, 7.50, 0.075),
		"gemini-4-carbon":        promoThenList,
		"gemini-4-argon":         promoThenList,
		"gemini-3.8-flash":       flat(0.75, 3.75, 0.075),
		"gemini-3.7-flash":       flat(0.75, 3.75, 0.075),
		"gemini-3.6-flash":       flat(0.75, 3.75, 0.075),
		"gemini-3.5-flash":       flat(1.50, 9.00, 0.15),
		"gemini-3.5-flash-lite":  flat(0.30, 2.50, 0.03),
		"gemini-3.1-flash-lite":  flat(0.25, 1.50, 0.025),
		"gemini-3-flash-preview": flat(0.50, 3.00, 0.05),
	}
	tbl := Default()
	if len(tbl) != len(want) {
		t.Fatalf("table has %d models, test knows %d — keep them in step", len(tbl), len(want))
	}
	for m, wps := range want {
		ps, ok := tbl[m]
		if !ok {
			t.Fatalf("%s missing", m)
		}
		if len(ps) != len(wps) {
			t.Fatalf("%s: %d periods, test knows %d — a price change is appended only once it has happened, and this test must then pin every period", m, len(ps), len(wps))
		}
		for i, w := range wps {
			p := ps[i]
			if w.from == "" {
				if !p.From.IsZero() {
					t.Fatalf("%s period %d: starts at %s, want open", m, i+1, p.From.Format(time.RFC3339))
				}
			} else if want := instant(t, w.from); !p.From.Equal(want) {
				t.Fatalf("%s period %d: starts at %s, want %s", m, i+1, p.From.Format(time.RFC3339), w.from)
			}
			r := p.Rates
			if r.InputPerMTok != w.p[0] || r.OutputPerMTok != w.p[1] {
				t.Fatalf("%s period %d: %v/%v want %v/%v", m, i+1, r.InputPerMTok, r.OutputPerMTok, w.p[0], w.p[1])
			}
			// The cached-input column is pinned as a price, not as a ratio: the
			// Gemini 3 rows are a tenth of input, the Gemini 4 rows a twentieth,
			// and assuming one ratio for all is how Argon shipped at twice its
			// cached price.
			if got := r.InputPerMTok * r.CacheReadMultiplier; math.Abs(got-w.p[2]) > 1e-9 {
				t.Fatalf("%s period %d: cached input $%v per 1M, want $%v", m, i+1, got, w.p[2])
			}
			// Every Gemini 4 / Gemini 3 row on the page prices non-global at 1.1×;
			// grounding is $14 per 1,000 Grounding Queries (the row shared by
			// Gemini 3 and 4 — the $35 row on the page belongs to Gemini 2.x).
			if r.NonGlobalMultiplier != 1.1 || r.GroundingPerReq != 0.014 {
				t.Fatalf("%s period %d modifiers: %+v", m, i+1, r)
			}
		}
	}
	if VerifiedOn == "" {
		t.Fatal("VerifiedOn must name the day the table was checked")
	}
	if err := tbl.Validate(); err != nil {
		t.Fatal(err)
	}
}

// The 2026-12-01 change of 4 Carbon and 4 Argon takes effect at midnight US
// Pacific Time, which is 08:00 UTC and 17:00 in Japan: a call one second
// earlier is still at the promotional price.
func TestGemini4PromotionEndsAtPacificMidnight(t *testing.T) {
	if m, ok := Default().Resolve("google/gemini-4-argon"); !ok || m != "gemini-4-argon" {
		t.Fatalf("Resolve: %q %v", m, ok)
	}
	tbl := Default()
	for _, m := range []string{"gemini-4-carbon", "gemini-4-argon", "google/gemini-4-argon"} {
		before, _ := tbl.Lookup(m, instant(t, "2026-12-01T16:59:59+09:00"))
		at, _ := tbl.Lookup(m, instant(t, "2026-12-01T08:00:00Z"))
		if before.InputPerMTok != 2.00 || before.OutputPerMTok != 10.00 {
			t.Errorf("%s one second before: %v/%v, want 2/10", m, before.InputPerMTok, before.OutputPerMTok)
		}
		if at.InputPerMTok != 4.00 || at.OutputPerMTok != 20.00 {
			t.Errorf("%s at the boundary: %v/%v, want 4/20", m, at.InputPerMTok, at.OutputPerMTok)
		}
	}
}

// The table states only prices in force (ADR-0001 §3): a scheduled price is
// not written ahead of time, so no built-in period may start after the day the
// table was verified.
func TestDefaultTableHoldsNoScheduledPrice(t *testing.T) {
	verified, err := time.Parse("2006-01-02", VerifiedOn)
	if err != nil {
		t.Fatalf("VerifiedOn %q is not a date: %v", VerifiedOn, err)
	}
	endOfDay := verified.AddDate(0, 0, 1)
	for m, ps := range Default() {
		for _, p := range ps {
			if !p.From.Before(endOfDay) {
				t.Errorf("%s: period from %s starts after VerifiedOn %s — write it once it has happened", m, p.From.Format(time.RFC3339), VerifiedOn)
			}
		}
	}
}

func instant(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A synthetic model with two price changes, one on a PST midnight and one on
// a PDT midnight — the offsets differ, which is why each start is written as
// a literal instant rather than derived from a zone.
func scheduled(t *testing.T) Table {
	return Table{"m": {
		{Rates: rates(0.75, 3.75)},
		{From: instant(t, "2027-01-01T00:00:00-08:00"), Rates: rates(1.50, 7.50)},
		{From: instant(t, "2027-07-01T00:00:00-07:00"), Rates: rates(2.00, 9.00)},
	}}
}

func TestLookupPicksThePeriodInForce(t *testing.T) {
	tbl := scheduled(t)
	if err := tbl.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		at   string
		want float64
	}{
		{"2026-12-31T23:59:59-08:00", 0.75},
		{"2027-01-01T07:59:59Z", 0.75},
		{"2027-01-01T07:59:59.999999999Z", 0.75},
		{"2027-01-01T08:00:00Z", 1.50}, // exactly at the start: the new price
		{"2027-01-01T08:00:01Z", 1.50},
		{"2027-01-01T17:00:00+09:00", 1.50}, // 17:00 JST is the same instant
		{"2027-07-01T06:59:59Z", 1.50},
		{"2027-07-01T07:00:00Z", 2.00}, // PDT midnight is 07:00Z, not 08:00Z
		{"2027-07-01T07:00:01Z", 2.00},
		{"2030-01-01T00:00:00Z", 2.00},
	}
	for _, c := range cases {
		r, ok := tbl.Lookup("m", instant(t, c.at))
		if !ok || r.InputPerMTok != c.want {
			t.Errorf("at %s: got %v (ok=%v), want %v", c.at, r.InputPerMTok, ok, c.want)
		}
	}
	// A record without a timestamp — zero time here, 1970 once stored — falls
	// in the first period, so repricing it never depends on the clock.
	for _, at := range []time.Time{{}, time.Unix(0, 0)} {
		if r, _ := tbl.Lookup("m", at); r.InputPerMTok != 0.75 {
			t.Errorf("at %v: got %v, want the first period", at, r.InputPerMTok)
		}
	}
	// The snapshot-suffix normalisation reaches the same periods.
	if r, ok := tbl.Lookup("m-001", instant(t, "2027-02-01T00:00:00Z")); !ok || r.InputPerMTok != 1.50 {
		t.Errorf("m-001: %v ok=%v", r.InputPerMTok, ok)
	}
	if got := tbl.Current(instant(t, "2027-02-01T00:00:00Z"))["m"].InputPerMTok; got != 1.50 {
		t.Errorf("Current: %v", got)
	}
}

func TestKnownIgnoresTime(t *testing.T) {
	tbl := scheduled(t)
	if !tbl.Known("m") || !tbl.Known("m@default") || tbl.Known("other") || tbl.Known("") {
		t.Fatal("Known must answer by model id alone")
	}
	if (Table{"empty": nil}).Known("empty") {
		t.Fatal("a model with no period is not priced")
	}
}

func TestValidateRejectsBrokenPeriods(t *testing.T) {
	at := instant(t, "2027-01-01T08:00:00Z")
	cases := map[string]Table{
		"no period":        {"m": nil},
		"first not open":   {"m": {{From: at, Rates: rates(1, 1)}}},
		"second not later": {"m": {{Rates: rates(1, 1)}, {From: at, Rates: rates(2, 2)}, {From: at, Rates: rates(3, 3)}}},
		"second open":      {"m": {{Rates: rates(1, 1)}, {Rates: rates(2, 2)}}},
		"fractional":       {"m": {{Rates: rates(1, 1)}, {From: at.Add(500 * time.Millisecond), Rates: rates(2, 2)}}},
	}
	for name, tbl := range cases {
		if err := tbl.Validate(); err == nil || !strings.Contains(err.Error(), "m:") {
			t.Errorf("%s: want an error naming the model, got %v", name, err)
		}
	}
}

func TestLookupNormalizes(t *testing.T) {
	tbl := Default()
	for _, id := range []string{"gemini-3.5-flash", "gemini-3.5-flash-001", "gemini-3.5-flash@default"} {
		if !tbl.Known(id) {
			t.Fatalf("%s should resolve", id)
		}
	}
	// A suffix that is not a 3-digit snapshot must not strip the model apart.
	if !tbl.Known("gemini-3.5-flash-lite") {
		t.Fatal("-lite is part of the id, not a suffix")
	}
	if tbl.Known("gemini-3.1-pro-preview") {
		t.Fatal("a tiered model deliberately absent must stay unknown")
	}
	if tbl.Known("") {
		t.Fatal("empty model must be unknown")
	}
}

// gem-agent records the model name as configured, and Vertex accepts Google's
// publisher-qualified forms — "google/gemini-4-argon" was the first Argon id
// seen in a real transcript.
func TestLookupStripsGooglePublisher(t *testing.T) {
	tbl := Default()
	want, _ := tbl.Lookup("gemini-4-argon", time.Time{})
	for _, id := range []string{
		"google/gemini-4-argon",
		"publishers/google/models/gemini-4-argon",
		"projects/p/locations/global/publishers/google/models/gemini-4-argon",
		"google/gemini-4-carbon",
		"gemini-4-carbon@default",
		"google/gemini-4-hydrogen",
		"gemini-4-hydrogen@default",
		"gemini-4-hydrogen-001",
		"google/gemini-4-neon",
		"gemini-4-neon@default",
		"google/gemini-helium",
		"gemini-helium@default",
		"google/gemini-3.5-flash-001", // the snapshot suffix still applies
		"google/gemini-3.5-flash@default",
	} {
		if !tbl.Known(id) {
			t.Errorf("%s should resolve", id)
		}
	}
	if got, _ := tbl.Lookup("google/gemini-4-argon", time.Time{}); got != want {
		t.Fatalf("google/gemini-4-argon priced %+v, want %+v", got, want)
	}
	for _, id := range []string{
		"meta/gemini-4-argon", // another publisher is not Gemini's price
		"publishers/meta/models/gemini-4-argon",
		"xpublishers/google/models/gemini-4-argon",
		"google/",
		"google/gemini-3.1-pro-preview",    // deliberately absent stays absent
		"gemini-4-carbon-cyber-permissive", // a separate model id, not added: not Carbon's row by name
		"gemini-4-neon-cyber",              // the page's row of 2026-12-01, same prices as Neon, not added (CHANGELOG 0.3.1)
		"gemini-4-neon-cyber-permissive",   // the same row as printed on 2026-12-19, not added
		"gemini-titanium",                  // listed at $6 / $30 but restricted, id unpublished: not added
		"gemini-helium-lite",               // a different model, should one appear, is not Helium's price
		"gemini-4-hydrogen-lite",           // a different model, should one appear, is not Hydrogen's price
		"meta/gemini-4-hydrogen",
	} {
		if tbl.Known(id) {
			t.Errorf("%s must stay unknown", id)
		}
	}
	// An exact config key in the qualified form wins over the stripped id.
	own := Table{"google/m": Flat(rates(9, 9)), "m": Flat(rates(1, 1))}
	if r, _ := own.Lookup("google/m", time.Time{}); r.InputPerMTok != 9 {
		t.Fatalf("exact key must win, got %+v", r)
	}
}

func TestStandardRatesCarryModifiers(t *testing.T) {
	r := StandardRates(2, 8)
	if r.InputPerMTok != 2 || r.OutputPerMTok != 8 || r.CacheReadMultiplier != 0.1 || r.NonGlobalMultiplier != 1.1 || r.GroundingPerReq != 0.014 {
		t.Fatalf("%+v", r)
	}
}
