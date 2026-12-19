// Package pricing holds the per-model Vertex AI rate table. It is
// self-contained (no I/O, no other core deps) so the cost engine stays pure.
package pricing

import (
	"fmt"
	"strings"
	"time"
)

// Rates are USD prices per 1,000,000 tokens for one model, plus the
// modifiers the cost engine applies.
type Rates struct {
	InputPerMTok  float64 `json:"input_per_mtok"`  // prompt tokens that were not served from cache
	OutputPerMTok float64 `json:"output_per_mtok"` // output AND thinking tokens ("answer and reasoning" share one price)

	// CacheReadMultiplier × InputPerMTok is the price of a cached prompt
	// token. 0.1 for every Gemini 3 model on the pricing page and 0.05 for the
	// Gemini 4 models, which is why it is kept per model and not a constant.
	CacheReadMultiplier float64 `json:"cache_read_multiplier"`

	// GroundingPerReq is the per-request charge for Grounding with Google
	// Search, added once per web_search call. It is invisible in the token
	// counts, which is why it is a separate field (gem-agent ADR-0057 lesson).
	// The page bills per Grounding *Query* and one prompt may issue several,
	// so one charge per call is a lower bound; the 5,000 free queries per
	// month are not modelled (list price, not the invoice).
	GroundingPerReq float64 `json:"grounding_per_req"`

	// NonGlobalMultiplier scales the whole cost when the session billed
	// against a regional endpoint instead of "global" (the pricing page's
	// "non-global" column is 1.1× across the board).
	NonGlobalMultiplier float64 `json:"non_global_multiplier"`
}

// Period is the rates in force from From onward, until the next period of the
// same model starts. The zero From opens the first period from the beginning
// of time (ADR-0001).
type Period struct {
	From time.Time
	Rates
}

// Table maps a model id to its periods, ordered by From, the first one open.
// A model whose price has never changed has exactly one period. The built-in
// Default is overridden by the user's config.toml [pricing.models] section at
// load time.
type Table map[string][]Period

// Flat is the period list of a model priced the same at every date.
func Flat(r Rates) []Period { return []Period{{Rates: r}} }

// Standard modifiers, from the Vertex AI pricing page (see VerifiedOn).
const (
	cacheReadMult       = 0.10        // Gemini 3 rows: cached input is a tenth of input
	gemini4CacheReadMul = 0.05        // Gemini 4 table: $0.10 cached at $2 input, $0.075 at $1.50, $0.15 at $3 (and $0.20 at $4)
	groundingPerReq     = 14.0 / 1000 // "$14 per 1,000 Grounding Queries" (Gemini 3 / 4 row; the $35 row is Gemini 2.x)
	nonGlobalMultiplier = 1.10
)

// VerifiedOn is the date the built-in table was last checked, column by
// column, against the Vertex AI pricing page (Gemini 4 and Gemini 3 sections:
// global and non-global rows, cached-input column, grounding table). `models`
// prints it so a reader can judge how stale the table may be.
//
// The table states only prices in force on VerifiedOn. The page also lists
// prices scheduled for a later date (3.8 / 3.7 / 3.6 Flash from 2027-01-01;
// cache-write prices for 4 Hydrogen and Helium, $1.875, and 4 Neon, $3.75 per
// 1M tokens, "effective January 12, 2027" — a charge the engine has no
// dimension for yet); those are not written ahead of time, because a scheduled
// change can be cancelled. Once a sync confirms it happened, it is APPENDED as a
// period starting at midnight US Pacific Time on its date — written as a
// literal RFC 3339 instant — never written over the old price, so `reprice`
// corrects records made after the change and leaves earlier ones alone
// (ADR-0001). 4 Carbon and 4 Argon went from the promotional $2 / $10 to
// $4 / $20 on 2026-12-01 that way.
//
// The promotional prices in force (3.8 / 3.7 / 3.6 Flash) and the ones that
// ended (4 Carbon and 4 Argon, through 2026-11-30) are the page's starred
// rows, "provided through 50% credits back on net spend": the table states
// the net price, as the page's own rows do. Cloud Billing shows the full
// charge with the credit as a separate line.
//
// Read on VerifiedOn but not printed by the page: the Standard table had no
// output row for Gemini 3 Flash Preview. Its $3.00 is carried forward; the
// Priority ($5.40, 1.8×) and Batch ($1.50, 0.5×) rows read on 2026-11-19 both
// derived from it.
//
// Listed on VerifiedOn and deliberately not in the table: Gemini Titanium
// ($6 / $30) — access is restricted to selected partners and its model id is
// not published (the publisher-model lookup finds no gemini-titanium); and the
// Cyber Permissive rows of 4 Neon, 4 Carbon and 4 Argon — separate model ids
// on allowlisted access, outside the promotion. Such an id shows as unpriced
// rather than being priced silently.
const VerifiedOn = "2026-12-19"

// StandardRates returns a Rates for the given base prices with the standard
// modifiers. It is the starting point for a model defined purely in the
// user's config, so two prices still yield correct cache and region handling.
func StandardRates(input, output float64) Rates { return rates(input, output) }

func rates(input, output float64) Rates {
	return Rates{
		InputPerMTok:        input,
		OutputPerMTok:       output,
		CacheReadMultiplier: cacheReadMult,
		GroundingPerReq:     groundingPerReq,
		NonGlobalMultiplier: nonGlobalMultiplier,
	}
}

// gemini4Rates is rates with the Gemini 4 cached-input ratio.
func gemini4Rates(input, output float64) Rates {
	r := rates(input, output)
	r.CacheReadMultiplier = gemini4CacheReadMul
	return r
}

// start parses a period start written as a literal RFC 3339 instant. The
// strings are constants in Default, so a typo panics on the first test run.
func start(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(fmt.Sprintf("pricing: bad period start %q: %v", s, err))
	}
	return t
}

// Default returns the built-in rate table: USD per 1M tokens on the global
// endpoint, verified on VerifiedOn. Override or extend via config.toml
// [pricing.models]. Unknown models are absent by design → zero cost, and
// ingest / report surface them as unpriced.
//
// Flash-class models and the Gemini 4 models have no long-context premium
// (Flash's ≤200k and >200k columns carry the same price; the Gemini 4 rows have
// no tier), so one rate per period, whatever the prompt length, is exact.
// Tiered models (3.1 Pro preview: a higher rate above 200k prompt tokens) are
// not in the table — the cost engine has no prompt-length tier, so pricing
// them flat would silently under-count long prompts.
func Default() Table {
	return Table{
		"gemini-4-neon":     Flat(gemini4Rates(3.00, 15.00)),
		"gemini-4-hydrogen": Flat(gemini4Rates(1.50, 7.50)),
		// Gemini Helium is a row of the page's Gemini 4 table, though its id
		// has no "4": the Gemini 4 cached ratio and footnotes apply.
		"gemini-helium": Flat(gemini4Rates(1.50, 7.50)),
		"gemini-4-carbon": {
			{Rates: gemini4Rates(2.00, 10.00)}, // promotional, through 2026-11-30
			{From: start("2026-12-01T00:00:00-08:00"), Rates: gemini4Rates(4.00, 20.00)},
		},
		"gemini-4-argon": {
			{Rates: gemini4Rates(2.00, 10.00)}, // promotional, through 2026-11-30
			{From: start("2026-12-01T00:00:00-08:00"), Rates: gemini4Rates(4.00, 20.00)},
		},
		"gemini-3.8-flash":       Flat(rates(0.75, 3.75)),
		"gemini-3.7-flash":       Flat(rates(0.75, 3.75)),
		"gemini-3.6-flash":       Flat(rates(0.75, 3.75)),
		"gemini-3.5-flash":       Flat(rates(1.50, 9.00)),
		"gemini-3.5-flash-lite":  Flat(rates(0.30, 2.50)),
		"gemini-3.1-flash-lite":  Flat(rates(0.25, 1.50)),
		"gemini-3-flash-preview": Flat(rates(0.50, 3.00)),
	}
}

// Periods returns a model's periods and whether it is known. It tries an
// exact match, then the id with a trailing "@<version>" or a "-NNN" numeric
// snapshot suffix removed ("gemini-3.5-flash-001" → "gemini-3.5-flash"), then
// the same for the id with Google's publisher qualification removed
// ("google/gemini-4-argon" or "…publishers/google/models/gemini-4-argon" →
// "gemini-4-argon"): gem-agent records the model name as configured, and Vertex
// accepts the qualified forms.
func (t Table) Periods(model string) ([]Period, bool) {
	for _, c := range candidates(model) {
		if ps, ok := t[c]; ok && len(ps) > 0 {
			return ps, true
		}
	}
	return nil, false
}

// Resolve returns the table key a model id is priced under — the id itself,
// or the base model a snapshot suffix or Google's publisher qualification
// resolves to, as Periods resolves it.
func (t Table) Resolve(model string) (string, bool) {
	for _, c := range candidates(model) {
		if ps, ok := t[c]; ok && len(ps) > 0 {
			return c, true
		}
	}
	return "", false
}

// Known reports whether a model is priced at all, at any date. Whether a
// model is known never depends on time, so the unknown-model warnings and
// the unpriced counts use this rather than Lookup.
func (t Table) Known(model string) bool {
	_, ok := t.Periods(model)
	return ok
}

// Lookup returns the rates in force for a model at the instant at: the last
// period whose From is at or before it, so a call made exactly at a period's
// start takes the new price. A zero at (a record without a timestamp) falls
// in the first period, which is open from the beginning.
func (t Table) Lookup(model string, at time.Time) (Rates, bool) {
	ps, ok := t.Periods(model)
	if !ok {
		return Rates{}, false
	}
	r := ps[0].Rates
	for _, p := range ps[1:] {
		if p.From.After(at) {
			break
		}
		r = p.Rates
	}
	return r, true
}

// Validate checks the invariants every pricing path relies on: each model has
// at least one period, the first is open (zero From), the rest start at
// strictly increasing instants, and every start is a whole second — the store
// keeps timestamps in whole seconds, and a fractional start would let ingest
// (full precision) and reprice (stored seconds) pick different periods.
func (t Table) Validate() error {
	for m, ps := range t {
		if len(ps) == 0 {
			return fmt.Errorf("%s: no price period", m)
		}
		if !ps[0].From.IsZero() {
			return fmt.Errorf("%s: the first period must be open (it starts at %s)", m, ps[0].From.Format(time.RFC3339))
		}
		for i := 1; i < len(ps); i++ {
			if ps[i].From.IsZero() || !ps[i].From.After(ps[i-1].From) {
				return fmt.Errorf("%s: period %d must start after period %d", m, i+1, i)
			}
			if ps[i].From.Nanosecond() != 0 {
				return fmt.Errorf("%s: period %d starts at a fractional second (%s)", m, i+1, ps[i].From.Format(time.RFC3339Nano))
			}
		}
	}
	return nil
}

// Current returns, for every model, the rates in force at now.
func (t Table) Current(now time.Time) map[string]Rates {
	out := make(map[string]Rates, len(t))
	for m := range t {
		out[m], _ = t.Lookup(m, now)
	}
	return out
}

func candidates(m string) []string {
	out := suffixCandidates(m)
	if b := stripGooglePublisher(m); b != m {
		out = append(out, suffixCandidates(b)...)
	}
	return out
}

// stripGooglePublisher removes Google's publisher qualification from a model
// id: the "google/<model>" shorthand or a resource name ending in
// "publishers/google/models/<model>". Only Google's publisher is removed — the
// table prices Gemini, and another publisher's model must stay unknown.
func stripGooglePublisher(m string) string {
	const resource = "publishers/google/models/"
	if i := strings.LastIndex(m, resource); i >= 0 && (i == 0 || m[i-1] == '/') {
		m = m[i+len(resource):]
	} else if strings.HasPrefix(m, "google/") {
		m = m[len("google/"):]
	}
	return m
}

func suffixCandidates(m string) []string {
	out := []string{m}
	if i := strings.IndexByte(m, '@'); i > 0 {
		out = append(out, m[:i])
	}
	if b := stripNumericSuffix(m); b != m {
		out = append(out, b)
	}
	return out
}

// stripNumericSuffix removes a trailing "-NNN" (three digits) snapshot suffix.
func stripNumericSuffix(m string) string {
	i := strings.LastIndexByte(m, '-')
	if i <= 0 || len(m)-i != 4 {
		return m
	}
	for _, c := range m[i+1:] {
		if c < '0' || c > '9' {
			return m
		}
	}
	return m[:i]
}
