package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/budget"
	"github.com/nlink-jp/gem-usage-lens/core/pricing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func isolateHome(t *testing.T) {
	t.Helper()
	// Both homes, so the developer's real config is never picked up.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func TestLoadMissingIsNotAnError(t *testing.T) {
	isolateHome(t)
	cfg, path, found, err := Load("")
	if err != nil || found || cfg == nil || path == "" {
		t.Fatalf("%v %v %v %q", cfg, found, err, path)
	}
	if !strings.HasSuffix(path, filepath.Join("gem-usage-lens", "config.toml")) {
		t.Fatalf("canonical path: %s", path)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	p := write(t, "[sources]\nsession_root = \"/x\"\n") // typo: session_root
	if _, _, _, err := Load(p); err == nil || !strings.Contains(err.Error(), "session_root") {
		t.Fatalf("unknown key must be an error naming it: %v", err)
	}
}

func TestPricingOverridesInherit(t *testing.T) {
	p := write(t, `
[pricing.models."gemini-3.7-flash"]
input_per_mtok = 1.5

[pricing.models."gemini-9"]
input_per_mtok = 2.0
output_per_mtok = 8.0
cache_read_multiplier = 0.25
`)
	cfg, _, found, err := Load(p)
	if err != nil || !found {
		t.Fatal(err)
	}
	tbl := cfg.PricingTable(pricing.Default())
	r := tbl["gemini-3.7-flash"][0].Rates
	if r.InputPerMTok != 1.5 || r.OutputPerMTok != 3.75 || r.CacheReadMultiplier != 0.1 || r.GroundingPerReq != 0.014 || r.NonGlobalMultiplier != 1.1 {
		t.Fatalf("partial override must inherit the rest: %+v", r)
	}
	n := tbl["gemini-9"][0].Rates
	if len(tbl["gemini-9"]) != 1 {
		t.Fatalf("a model new to the table gets one open period: %+v", tbl["gemini-9"])
	}
	if n.InputPerMTok != 2 || n.OutputPerMTok != 8 || n.CacheReadMultiplier != 0.25 || n.NonGlobalMultiplier != 1.1 || n.GroundingPerReq != 0.014 {
		t.Fatalf("new model must start from the standard modifiers: %+v", n)
	}
	if got := cfg.OverriddenModels(); len(got) != 2 || got[0] != "gemini-3.7-flash" || got[1] != "gemini-9" {
		t.Fatalf("%v", got)
	}
	// The base table is not mutated.
	if pricing.Default()["gemini-3.7-flash"][0].InputPerMTok != 0.75 {
		t.Fatal("Default mutated")
	}
}

// Config has no dates, so an override lands in every price period of the
// model, and an omitted field keeps each period's own value (ADR-0001 §5).
// Overriding the input or output price flattens the change, and that is named.
func TestPricingOverrideAppliesToEveryPeriod(t *testing.T) {
	boundary := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	base := pricing.Table{
		"sched": {
			{Rates: pricing.StandardRates(0.75, 3.75)},
			{From: boundary, Rates: pricing.StandardRates(1.50, 7.50)},
		},
		"flat": pricing.Flat(pricing.StandardRates(1, 5)),
	}
	p := write(t, `
[pricing.models."sched"]
cache_read_multiplier = 0.2

[pricing.models."flat"]
input_per_mtok = 2.0
`)
	cfg, _, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	tbl := cfg.PricingTable(base)
	if err := tbl.Validate(); err != nil {
		t.Fatal(err)
	}
	ps := tbl["sched"]
	if len(ps) != 2 || !ps[1].From.Equal(boundary) {
		t.Fatalf("the periods must survive an override: %+v", ps)
	}
	if ps[0].InputPerMTok != 0.75 || ps[1].InputPerMTok != 1.50 || ps[0].CacheReadMultiplier != 0.2 || ps[1].CacheReadMultiplier != 0.2 {
		t.Fatalf("override must reach every period and leave omitted fields per period: %+v", ps)
	}
	if base["sched"][0].CacheReadMultiplier != 0.1 || base["sched"][1].CacheReadMultiplier != 0.1 {
		t.Fatal("the base periods were mutated")
	}
	// Only a multiplier is overridden on the scheduled model, and "flat" has
	// no change to erase: nothing is flattened.
	if got := cfg.FlattenedModels(base); len(got) != 0 {
		t.Fatalf("nothing flattened, got %v", got)
	}

	p = write(t, `
[pricing.models."sched"]
output_per_mtok = 4.0
`)
	cfg, _, _, err = Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FlattenedModels(base); len(got) != 1 || got[0] != "sched" {
		t.Fatalf("an output override on a scheduled model flattens it: %v", got)
	}
	// A snapshot-alias key is its own flat entry, so it shadows the base
	// model's periods for calls made under that id — named as well.
	p2 := write(t, `
[pricing.models."sched-001"]
input_per_mtok = 1.0
`)
	cfg2, _, _, err := Load(p2)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg2.FlattenedModels(base); len(got) != 0 {
		t.Fatalf("an alias key is ShadowingAliases' case, not a flattened model: %v", got)
	}
	if got := cfg2.ShadowingAliases(base); len(got) != 1 || got[0] != (Alias{Key: "sched-001", Model: "sched"}) {
		t.Fatalf("an alias key over a scheduled model must be named: %v", got)
	}
	ps = cfg.PricingTable(base)["sched"]
	if ps[0].OutputPerMTok != 4 || ps[1].OutputPerMTok != 4 || ps[1].InputPerMTok != 1.50 {
		t.Fatalf("%+v", ps)
	}
}

func TestValidateRejectsNegative(t *testing.T) {
	p := write(t, "[pricing.models.\"m\"]\ninput_per_mtok = -1\n")
	if _, _, _, err := Load(p); err == nil {
		t.Fatal("negative rate must fail")
	}
	p = write(t, "[budget]\nmonthly_usd = -5\n")
	if _, _, _, err := Load(p); err == nil {
		t.Fatal("negative budget must fail")
	}
}

func TestBudgetAndSourcesOverrides(t *testing.T) {
	p := write(t, "[sources]\nsessions_root = \"/custom/sessions\"\n[budget]\nmonthly_usd = 120\nwarn_percent = 70\n")
	cfg, _, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SessionsRoot("/default") != "/custom/sessions" {
		t.Fatal("sessions_root")
	}
	if cfg.NagentSessionsRoot("/nagent-default") != "/nagent-default" {
		t.Fatal("an absent nagent_sessions_root must keep the default")
	}
	lim := cfg.BudgetLimits(budget.DefaultLimits())
	if lim.USD != 120 || lim.WarnPercent != 70 || lim.CriticalPercent != 95 || lim.Tokens != 0 {
		t.Fatalf("%+v", lim)
	}
	var nilCfg *Config
	if nilCfg.SessionsRoot("/d") != "/d" || nilCfg.NagentSessionsRoot("/n") != "/n" || nilCfg.BudgetLimits(budget.DefaultLimits()).WarnPercent != 80 {
		t.Fatal("nil config must be the defaults")
	}
}

func TestLoadFindsXDGThenDotConfig(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dot := filepath.Join(home, ".config", "gem-usage-lens")
	os.MkdirAll(dot, 0o700)
	os.WriteFile(filepath.Join(dot, "config.toml"), []byte("[budget]\nmonthly_usd = 1\n"), 0o600)
	cfg, path, found, err := Load("")
	if err != nil || !found || *cfg.Budget.MonthlyUSD != 1 || !strings.HasPrefix(path, dot) {
		t.Fatalf("~/.config not found: %v %v %s", err, found, path)
	}
	// XDG wins when both exist.
	xd := filepath.Join(xdg, "gem-usage-lens")
	os.MkdirAll(xd, 0o700)
	os.WriteFile(filepath.Join(xd, "config.toml"), []byte("[budget]\nmonthly_usd = 2\n"), 0o600)
	cfg, path, _, _ = Load("")
	if *cfg.Budget.MonthlyUSD != 2 || !strings.HasPrefix(path, xd) {
		t.Fatalf("XDG must win: %s", path)
	}
}

func TestNagentSessionsRoot(t *testing.T) {
	p := write(t, "[sources]\nnagent_sessions_root = \" /custom/nagent \"\n")
	cfg, _, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.NagentSessionsRoot("/default"); got != "/custom/nagent" {
		t.Fatalf("nagent_sessions_root: %q", got)
	}
	if got := cfg.SessionsRoot("/gem-default"); got != "/gem-default" {
		t.Fatalf("nagent_sessions_root must not move gem-agent's root: %q", got)
	}
}

// An alias or publisher-qualified key over a model whose price changes is its
// own $0-based entry whatever fields it sets, so it is named even when it sets
// only a multiplier — the case that priced every call under that id at $0 with
// no warning, once 4 Carbon and 4 Argon gained a second period (ADR-0001
// Decision 5). An exact key, an alias of a flat model and an unknown model are
// not named.
func TestShadowingAliasesNamesAnyAliasOfAChangingModel(t *testing.T) {
	p := write(t, `
[pricing.models."gemini-4-carbon-001"]
non_global_multiplier = 1.2

[pricing.models."google/gemini-4-argon"]
cache_read_multiplier = 0.05

[pricing.models."gemini-4-argon"]
non_global_multiplier = 1.2

[pricing.models."gemini-4-neon-001"]
non_global_multiplier = 1.2

[pricing.models."gemini-9-new"]
input_per_mtok = 1.0
`)
	cfg, _, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	base := pricing.Default()
	want := []Alias{
		{Key: "gemini-4-carbon-001", Model: "gemini-4-carbon"},
		{Key: "google/gemini-4-argon", Model: "gemini-4-argon"},
	}
	got := cfg.ShadowingAliases(base)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if f := cfg.FlattenedModels(base); len(f) != 0 {
		t.Fatalf("multiplier-only overrides flatten nothing: %v", f)
	}
	// What the note is about: the alias entry has no price of its own.
	if r, _ := cfg.PricingTable(base).Lookup("gemini-4-carbon-001", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)); r.InputPerMTok != 0 {
		t.Fatalf("the alias entry starts from $0: %+v", r)
	}
	var nilCfg *Config
	if nilCfg.ShadowingAliases(base) != nil {
		t.Fatal("no config, no alias")
	}
}
