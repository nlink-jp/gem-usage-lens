// Package cost computes list-price-equivalent (notional) cost from usage +
// rates. Every function here is pure — no I/O, no globals.
package cost

import (
	"github.com/nlink-jp/gem-usage-lens/core/model"
	"github.com/nlink-jp/gem-usage-lens/core/pricing"
)

const perMillion = 1_000_000.0

// Compute returns the notional (Vertex AI list-price) cost of one model call.
//
// Accounting (gem-agent ADR-0057 §2):
//
//	uncached prompt = (Prompt − Cached)  × InputPerMTok
//	cached prompt   = Cached             × InputPerMTok × CacheReadMultiplier
//	tool prompt     = ToolPrompt         × InputPerMTok   — tool results fed back as input; 0 on a web_search
//	output          = (Output + Thoughts) × OutputPerMTok   — thinking bills as output
//	grounding       = GroundingPerReq once, when the call was a web_search
//
// A web_search call's tool prompt is free: that call enables Google Search
// alone, so its tool prompt is what grounding fed back, and the pricing page's
// grounding table says "Input tokens provided by Grounding with Google Search
// … are not charged". A web_fetch call's (URL context) bills at the input
// price. Every web_search record read so far carried a tool prompt of 0. The
// sentence is the Gemini 3 / 4 grounding table's; a model priced only in the
// user's config (a Gemini 2.x, say) gets the same rule.
//
// The subtotal is scaled by NonGlobalMultiplier when the session billed
// against a regional endpoint. Cached is a share of Prompt, so subtracting it
// is what keeps a cache hit from being charged twice; a Cached larger than
// Prompt (never observed) is clamped rather than produce a negative line.
func Compute(u model.Usage, r pricing.Rates, source model.Source, location string) float64 {
	perTok := func(n int64, ratePerMTok float64) float64 {
		return float64(n) / perMillion * ratePerMTok
	}
	uncached := u.Prompt - u.Cached
	if uncached < 0 {
		uncached = 0
	}
	subtotal := perTok(uncached, r.InputPerMTok) +
		perTok(u.Cached, r.InputPerMTok*r.CacheReadMultiplier) +
		perTok(u.Output+u.Thoughts, r.OutputPerMTok)
	if source == model.SourceWebSearch {
		subtotal += r.GroundingPerReq
	} else {
		subtotal += perTok(u.ToolPrompt, r.InputPerMTok)
	}
	if !model.IsGlobal(location) {
		subtotal *= r.NonGlobalMultiplier
	}
	return subtotal
}

// ComputeRecord resolves the rates in force for the record's model at the
// record's own timestamp (ADR-0001) and returns a Cost. A record whose model
// is absent from the table costs 0 — which is what `unpriced` reporting
// exists to catch.
func ComputeRecord(rec model.UsageRecord, t pricing.Table) model.Cost {
	// Only Vertex calls are priced (ADR-0002 decision 4): a call on another
	// backend — a local OpenAI-compatible server above all — never reaches the
	// rate lookup, whose publisher-prefix stripping could otherwise give a
	// local "google/gemma-…" a Vertex price.
	if !model.Priced(rec.BackendKind) {
		return model.Cost{}
	}
	r, ok := t.Lookup(rec.Model, rec.Timestamp)
	if !ok {
		return model.Cost{}
	}
	return model.Cost{ListPriceUSD: Compute(rec.Usage, r, rec.Source, rec.Location)}
}
