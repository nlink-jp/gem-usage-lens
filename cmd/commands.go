package cmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/aggregate"
	"github.com/nlink-jp/gem-usage-lens/core/collect"
	"github.com/nlink-jp/gem-usage-lens/core/config"
	"github.com/nlink-jp/gem-usage-lens/core/ingest"
	"github.com/nlink-jp/gem-usage-lens/core/model"
	"github.com/nlink-jp/gem-usage-lens/core/platform"
	"github.com/nlink-jp/gem-usage-lens/core/pricing"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// notionalNote closes every cost display. Costs here are the Vertex AI list
// price applied to the transcript's token counts — not the bill.
const notionalNote = "Costs are a Vertex AI list-price EQUIVALENT (notional), not an actual bill."

// --- shared helpers ---

// openStore opens the durable store at the OS-standard data dir.
func openStore() (store.Store, string, error) {
	dataDir, err := platform.DataDir()
	if err != nil {
		return nil, "", err
	}
	dbPath := filepath.Join(dataDir, "usage.db")
	st, err := store.Open(dbPath)
	return st, dbPath, err
}

// configFlags holds the flags every source- or price-aware command shares,
// registered together so the precedence (flags > config file > defaults) is
// applied identically everywhere.
type configFlags struct {
	path               *string
	sessionsRoot       *string
	nagentSessionsRoot *string
}

func registerConfigFlags(fs *flag.FlagSet, withRoot bool) *configFlags {
	cf := &configFlags{
		path: fs.String("config", "", "path to config.toml (default: the first found among the search paths; see doctor)"),
	}
	if withRoot {
		cf.sessionsRoot = fs.String("sessions-root", "", "override the gem-agent sessions root")
		cf.nagentSessionsRoot = fs.String("nagent-sessions-root", "", "override the nagent sessions root")
	}
	return cf
}

// load reads the config file named by --config (or the first found). A
// missing file is not an error — it just means "no overrides".
func (cf *configFlags) load() (*config.Config, error) {
	cfg, _, _, err := config.Load(*cf.path)
	return cfg, err
}

// root resolves the effective gem-agent sessions root: flag > config > inferred.
func (cf *configFlags) root(cfg *config.Config) (string, error) {
	roots, err := cf.roots(cfg)
	if err != nil {
		return "", err
	}
	return roots[0].Path, nil
}

// roots resolves both sessions roots, gem-agent's first.
func (cf *configFlags) roots(cfg *config.Config) ([]collect.Root, error) {
	g, n, err := platform.DefaultRoots()
	if err != nil {
		return nil, err
	}
	return resolveRoots(g, n, cfg, deref(cf.sessionsRoot), deref(cf.nagentSessionsRoot)), nil
}

// readRoots resolves both roots and refuses overlapping ones, which would
// count one file twice (ADR-0002 decision 1; design §2.1).
func (cf *configFlags) readRoots(cfg *config.Config) ([]collect.Root, error) {
	roots, err := cf.roots(cfg)
	if err != nil {
		return nil, err
	}
	if err := collect.CheckOverlap(roots[0], roots[1]); err != nil {
		return nil, err
	}
	return roots, nil
}

// resolveRoots applies the documented precedence — flag > config > the
// runtime's state-dir variable > the inferred default — to each runtime and
// records which one decided it (ADR-0002 decision 1). Pure so it is testable.
func resolveRoots(gemDef, nagentDef platform.DefaultRoot, cfg *config.Config, gemFlag, nagentFlag string) []collect.Root {
	pick := func(def platform.DefaultRoot, configValue, flagValue string) (string, string) {
		if v := strings.TrimSpace(flagValue); v != "" {
			return v, collect.OriginFlag
		}
		if v := strings.TrimSpace(configValue); v != "" {
			return v, collect.OriginConfig
		}
		if def.FromEnv {
			return def.Path, collect.OriginEnv
		}
		return def.Path, collect.OriginDefault
	}
	var src config.Sources
	if cfg != nil {
		src = cfg.Sources
	}
	gPath, gOrigin := pick(gemDef, src.SessionsRoot, gemFlag)
	nPath, nOrigin := pick(nagentDef, src.NagentSessionsRoot, nagentFlag)
	return []collect.Root{collect.GemAgentRoot(gPath, gOrigin), collect.NagentRoot(nPath, nOrigin)}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// pricingTable returns the built-in table with the user's overrides applied.
func pricingTable(cfg *config.Config) pricing.Table {
	return cfg.PricingTable(pricing.Default())
}

// resolveTZ maps a --tz value to a location: "" / "local" → the machine's
// local time, "utc" → UTC, otherwise an IANA name. Day boundaries, "today"
// and "month" are computed in this zone; stored timestamps stay absolute.
func resolveTZ(s string) (*time.Location, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "local":
		return time.Local, nil
	case "utc":
		return time.UTC, nil
	default:
		loc, err := time.LoadLocation(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("bad --tz %q (want local | utc | an IANA name like Asia/Tokyo)", s)
		}
		return loc, nil
	}
}

// maxRelativeDays bounds "Nd" at a century: far past any record, and small
// enough that the calendar arithmetic cannot overflow.
const maxRelativeDays = 36500

// parseSince interprets a date (YYYY-MM-DD), a datetime, RFC3339, a relative
// "Nd", "today", or "month" (the 1st of the current month, 00:00), in loc.
// Empty means unbounded (0). `now` is injected for tests.
func parseSince(s string, loc *time.Location, now time.Time) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	n := now.In(loc)
	switch {
	case s == "today":
		y, m, d := n.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, loc).Unix(), nil
	case s == "month":
		return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, loc).Unix(), nil
	case strings.HasSuffix(s, "d"):
		k, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil {
			return 0, fmt.Errorf("bad relative range %q (want e.g. 7d)", s)
		}
		// "-5d" would count forward, into days that have no records yet.
		if k < 0 || k > maxRelativeDays {
			return 0, fmt.Errorf("bad relative range %q (want 0d to %dd, counted back from now)", s, maxRelativeDays)
		}
		return n.AddDate(0, 0, -k).Unix(), nil
	default:
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix(), nil
		}
		for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				return t.Unix(), nil
			}
		}
		t, err := time.ParseInLocation("2006-01-02", s, loc)
		if err != nil {
			return 0, fmt.Errorf("bad --since %q (want YYYY-MM-DD[THH:MM[:SS]] | RFC3339 | Nd | today | month)", s)
		}
		return t.Unix(), nil
	}
}

// parseUntil is like parseSince but for the end of a range: a bare date,
// "today" and "month" run to their last second in loc; a datetime is exact.
func parseUntil(s string, loc *time.Location, now time.Time) (int64, error) {
	s = strings.TrimSpace(s)
	switch n := now.In(loc); s {
	case "":
		return 0, nil
	case "today":
		s = n.Format("2006-01-02")
	case "month":
		return time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, loc).Add(-time.Second).Unix(), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		return t.AddDate(0, 0, 1).Add(-time.Second).Unix(), nil
	}
	return parseSince(s, loc, now)
}

// --- ingest ---

func runIngest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ExitOnError)
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := cf.load()
	if err != nil {
		return err
	}
	roots, err := cf.readRoots(cfg)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()

	st, dbPath, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := ingest.Run(st, roots, pricingTable(cfg), host)
	if err != nil {
		return err
	}
	fmt.Printf("ingest complete → %s\n", dbPath)
	fmt.Printf("  files scanned: %d", res.FilesScanned)
	for i, r := range roots {
		sep := ", "
		if i == 0 {
			sep = " ("
		}
		fmt.Printf("%s%s %d", sep, r.Name, res.ScannedByRoot[r.Name])
	}
	fmt.Println(")")
	fmt.Printf("  files changed: %d\n", res.FilesChanged)
	fmt.Printf("  new records:   %d\n", res.NewRecords)
	if res.ProjectsFilled > 0 {
		fmt.Printf("  project named: %d stored record(s) whose transcript names no project in a header, from its .project marker\n", res.ProjectsFilled)
	}
	if res.Legacy > 0 {
		fmt.Printf("  legacy:        %d record(s) from pre-ADR-0057 transcripts (their files under-count; see `verify`)\n", res.Legacy)
	}
	if res.Skipped > 0 {
		fmt.Printf("  skipped:       %d legacy side-call record(s) with no model to price\n", res.Skipped)
	}
	if res.ToolPromptDerived > 0 {
		fmt.Printf("  tool prompt:   %d record(s) carried tool-result tokens only inside total; derived and billed as input\n", res.ToolPromptDerived)
	}
	if res.ChecksumMismatches > 0 {
		fmt.Printf("  checksum:      %d record(s) where prompt+output+thoughts+tool_prompt != total (see `verify`)\n", res.ChecksumMismatches)
	}
	if res.FileErrors > 0 {
		fmt.Printf("  file errors:   %d (skipped)\n", res.FileErrors)
	}
	if res.SkippedFiles > 0 {
		fmt.Printf("  not read:      %d file(s) under the gem-agent root named like nagent's keys (%q…)\n", res.SkippedFiles, collect.NagentKeyPrefix)
	}
	printUnknownModels(os.Stderr, res.UnknownModels)
	return rootErrors(res.RootErrors)
}

// rootErrors turns the roots whose listing failed into one error, so the
// command exits non-zero after ingesting the others (design §2.5).
func rootErrors(errs map[string]string) error {
	if len(errs) == 0 {
		return nil
	}
	names := make([]string, 0, len(errs))
	for name := range errs {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + ": " + errs[name]
	}
	return fmt.Errorf("could not read every sessions root (the others were ingested) — %s", strings.Join(parts, "; "))
}

// printUnknownModels warns about models that carry tokens but no price.
// Without this the records land in the store at $0 and the shortfall is
// invisible. (A GUI never sees this stream — that is what the summary's
// unpriced fields are for.)
func printUnknownModels(w io.Writer, unknown map[string]int) {
	if len(unknown) == 0 {
		return
	}
	names := make([]string, 0, len(unknown))
	for m := range unknown {
		names = append(names, m)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "\nwarning: %d model(s) are not in the rate table — those records cost $0:\n", len(names))
	for _, m := range names {
		fmt.Fprintf(w, "  %-28s %d record(s)\n", m, unknown[m])
	}
	fmt.Fprintln(w, "Price them in config.toml [pricing.models] (or update the built-in table), then run `gem-usage-lens reprice`.")
}

// --- reprice ---

func runReprice(args []string) error {
	fs := flag.NewFlagSet("reprice", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "report what would change without writing")
	cf := registerConfigFlags(fs, false)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := cf.load()
	if err != nil {
		return err
	}
	st, dbPath, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := ingest.Reprice(st, pricingTable(cfg), *dryRun)
	if err != nil {
		return err
	}
	verb := "repriced"
	if *dryRun {
		verb = "would reprice"
	}
	fmt.Printf("%s → %s\n", verb, dbPath)
	fmt.Printf("  records scanned: %d\n", res.Scanned)
	fmt.Printf("  records changed: %d\n", res.Changed)
	fmt.Printf("  cost:            $%.4f → $%.4f (Δ $%+.4f)\n",
		res.OldTotalUSD, res.NewTotalUSD, res.NewTotalUSD-res.OldTotalUSD)
	printUnknownModels(os.Stderr, res.UnknownModels)
	return nil
}

// --- report ---

func runReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	since := fs.String("since", "", `start of range (2026-09-01 | 7d | today | month)`)
	until := fs.String("until", "", "end of range (inclusive date)")
	groupBy := fs.String("group-by", "day", aggregate.DimensionValues+" (comma-separated)")
	source := fs.String("source", "", "filter by call source (main|risk|compact|web_search|...)")
	modelFilter := fs.String("model", "", "filter by model id (substring)")
	projectFilter := fs.String("project", "", "filter by project path (substring)")
	sortBy := fs.String("sort", "", "sort rows: "+aggregate.SortValues)
	top := fs.Int("top", 0, "keep only the top N rows after sorting (0 = all)")
	dense := fs.Bool("dense", false, "fill gaps in a time series with zero rows (single time group-by)")
	summary := fs.Bool("summary", false, "print period summary stats instead of rows")
	compare := fs.Bool("compare", false, "compare this period vs the preceding equal-length period (needs --since)")
	tz := fs.String("tz", "local", "timezone for day boundaries / today / month: local | utc | an IANA name")
	backendKind := fs.String("backend-kind", "", "which calls to count: "+aggregate.ScopeValues+" (vertex, the default, is what the Vertex bill covers)")
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if err := aggregate.SortConflictsWithDense(*sortBy, *dense); err != nil {
		return err
	}
	scope, err := aggregate.ParseScope(*backendKind)
	if err != nil {
		return err
	}
	loc, err := resolveTZ(*tz)
	if err != nil {
		return err
	}
	now := time.Now()
	sinceU, err := parseSince(*since, loc, now)
	if err != nil {
		return err
	}
	untilU, err := parseUntil(*until, loc, now)
	if err != nil {
		return err
	}

	st, _, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	// load applies the scope too, so both periods of --compare count the same
	// calls (design §2.7); out is what the scope left out.
	load := func(sinceU, untilU int64) (in, out []model.PricedRecord, err error) {
		recs, err := st.Query(store.Filter{Since: sinceU, Until: untilU, Source: model.Source(*source)})
		if err != nil {
			return nil, nil, err
		}
		in, out = aggregate.Partition(applyFilters(recs, *modelFilter, *projectFilter), scope)
		return in, out, nil
	}

	recs, excluded, err := load(sinceU, untilU)
	if err != nil {
		return err
	}

	switch {
	case *compare:
		if sinceU == 0 {
			return fmt.Errorf("--compare requires --since")
		}
		end := untilU
		if end == 0 {
			end = now.Unix()
		}
		// Both ends are included, so the previous period stops one second
		// before this one starts, and neither end reaches 0 ("unbounded").
		prev, prevExcluded, err := load(max(sinceU-(end-sinceU)-1, 1), max(sinceU-1, 1))
		if err != nil {
			return err
		}
		cmp := buildComparison(recs, prev, excluded, prevExcluded)
		if *asJSON {
			return printJSON(cmp)
		}
		printComparison(os.Stdout, cmp, scope)
		return nil

	case *summary:
		s := aggregate.Summarize(recs, excluded, loc)
		if *asJSON {
			return printJSON(s)
		}
		printSummary(os.Stdout, s, scope)
		return nil
	}

	dims, err := aggregate.ParseDimensions(*groupBy)
	if err != nil {
		return err
	}
	rows, err := aggregate.Aggregate(recs, dims, loc)
	if err != nil {
		return err
	}
	if *dense {
		if len(dims) != 1 || !aggregate.IsTimeDimension(dims[0]) {
			return fmt.Errorf("--dense requires a single time group-by (hour|day|week|month)")
		}
		start := time.Unix(sinceU, 0).UTC()
		if sinceU == 0 {
			start = earliestTimestamp(recs)
		}
		end := now.UTC()
		if untilU != 0 {
			end = time.Unix(untilU, 0).UTC()
		}
		if !start.IsZero() {
			rows = aggregate.DenseTimeRows(rows, dims[0], start, end, loc)
		}
	}
	if *sortBy != "" {
		if err := aggregate.SortRows(rows, *sortBy); err != nil {
			return err
		}
	}
	if *top > 0 && *top < len(rows) {
		rows = rows[:*top]
	}
	if *asJSON {
		return printJSON(rows)
	}
	printReport(os.Stdout, rows, false, scope != aggregate.ScopeVertex)
	printExcluded(os.Stdout, aggregate.Excluded(excluded), scope, true)
	return nil
}

// printExcluded says, in one line, what the scope left out of a table
// (ADR-0002 decision 5): nothing is dropped silently. In the Vertex scope what
// was left out is outside the Vertex cost; in another scope it may be the
// Vertex calls themselves, so the line says only that the scope left it out.
// flagHint points at --backend-kind, for the commands that have it.
func printExcluded(w io.Writer, ex map[string]aggregate.KindCount, scope aggregate.Scope, flagHint bool) {
	if len(ex) == 0 {
		return
	}
	kinds := make([]string, 0, len(ex))
	for k := range ex {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	parts := make([]string, len(kinds))
	for i, k := range kinds {
		parts[i] = fmt.Sprintf("%s %d call(s), %d tokens", k, ex[k].Records, ex[k].Tokens)
	}
	why := "not in the Vertex cost"
	if flagHint {
		why += " (see --backend-kind)"
	}
	if scope != aggregate.ScopeVertex {
		why = "outside --backend-kind " + string(scope)
	}
	fmt.Fprintf(w, "excluded: %s — %s\n", strings.Join(parts, "; "), why)
}

// earliestTimestamp returns the oldest non-zero record timestamp (UTC), or
// the zero time if none — used to bound --dense when no --since was given.
func earliestTimestamp(recs []model.PricedRecord) time.Time {
	var earliest time.Time
	for i := range recs {
		t := recs[i].Timestamp
		if t.IsZero() {
			continue
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest.UTC()
}

// applyFilters narrows records by model (substring) and project (substring).
func applyFilters(recs []model.PricedRecord, mdl, project string) []model.PricedRecord {
	if mdl == "" && project == "" {
		return recs
	}
	out := make([]model.PricedRecord, 0, len(recs))
	for _, r := range recs {
		if mdl != "" && !strings.Contains(r.Model, mdl) {
			continue
		}
		if project != "" && !strings.Contains(r.Project, project) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func printSummary(w io.Writer, s aggregate.Summary, scope aggregate.Scope) {
	period := "(no dated records)"
	if s.FirstDay != "" {
		period = s.FirstDay + " → " + s.LastDay
	}
	fmt.Fprintf(w, "period:  %s  (%d active days)\n", period, s.ActiveDays)
	fmt.Fprintf(w, "records: %d    tokens: prompt %d (cached %d) / output %d / thoughts %d / tool prompt %d / total %d\n",
		s.Records, s.PromptTokens, s.CachedTokens, s.OutputTokens, s.ThoughtsTokens, s.ToolPromptTokens, s.TotalTokens)
	fmt.Fprintf(w, "total:   $%.2f    daily avg: $%.2f\n", s.TotalUSD, s.DailyAvgUSD)
	if s.PeakDay != "" {
		fmt.Fprintf(w, "peak:    %s $%.2f    projection(30d): $%.2f\n", s.PeakDay, s.PeakUSD, s.Projection30USD)
	}
	if s.UnpricedRecords > 0 {
		fmt.Fprintf(w, "unpriced: %d record(s) stored at $0 — %s\n", s.UnpricedRecords, formatUnpriced(s.UnpricedModels))
		fmt.Fprintln(w, "  (model absent from the rate table when ingested; price it, then run `reprice`)")
	}
	if s.PartialRecords > 0 {
		fmt.Fprintf(w, "partial: %d record(s) from pre-ADR-0057 transcripts — totals are a lower bound\n", s.PartialRecords)
	}
	if s.ChecksumMismatches > 0 {
		fmt.Fprintf(w, "checksum: %d record(s) where the token buckets do not add up to total (run `verify`)\n", s.ChecksumMismatches)
	}
	if s.LocationAssumedRecords > 0 {
		fmt.Fprintf(w, "region:  %d Vertex call(s) priced as global — the transcript did not say their region\n", s.LocationAssumedRecords)
	}
	printExcluded(w, s.Excluded, scope, true)
	fmt.Fprintln(w, "\n"+notionalNote)
}

// formatUnpriced renders an unpriced-model breakdown as "model (n), model (n)".
func formatUnpriced(models map[string]int) string {
	names := make([]string, 0, len(models))
	for m := range models {
		names = append(names, m)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, m := range names {
		parts[i] = fmt.Sprintf("%s (%d)", m, models[m])
	}
	return strings.Join(parts, ", ")
}

// periodTotals is the cross-record sum used by --compare.
type periodTotals struct {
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

func totalsOf(recs, out []model.PricedRecord) periodTotals {
	t := periodTotals{Excluded: aggregate.Excluded(out)}
	for _, r := range recs {
		t.Records++
		t.PromptTokens += r.Usage.Prompt
		t.OutputTokens += r.Usage.Output
		t.ThoughtsTokens += r.Usage.Thoughts
		t.CachedTokens += r.Usage.Cached
		t.CostUSD += r.Cost.ListPriceUSD
	}
	return t
}

type comparison struct {
	Current  periodTotals `json:"current"`
	Previous periodTotals `json:"previous"`
}

func buildComparison(cur, prev, curOut, prevOut []model.PricedRecord) comparison {
	return comparison{Current: totalsOf(cur, curOut), Previous: totalsOf(prev, prevOut)}
}

func printComparison(w io.Writer, cmp comparison, scope aggregate.Scope) {
	c, p := cmp.Current, cmp.Previous
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "METRIC\tCURRENT\tPREVIOUS\tDELTA\tDELTA%")
	row := func(name string, cur, prev float64, money bool) {
		d := cur - prev
		pct := "—"
		if prev != 0 {
			pct = fmt.Sprintf("%+.1f%%", d/prev*100)
		}
		if money {
			fmt.Fprintf(tw, "%s\t$%.2f\t$%.2f\t%+.2f\t%s\n", name, cur, prev, d, pct)
		} else {
			fmt.Fprintf(tw, "%s\t%.0f\t%.0f\t%+.0f\t%s\n", name, cur, prev, d, pct)
		}
	}
	row("cost(USD)", c.CostUSD, p.CostUSD, true)
	row("prompt", float64(c.PromptTokens), float64(p.PromptTokens), false)
	row("output", float64(c.OutputTokens), float64(p.OutputTokens), false)
	row("thoughts", float64(c.ThoughtsTokens), float64(p.ThoughtsTokens), false)
	row("cached", float64(c.CachedTokens), float64(p.CachedTokens), false)
	row("records", float64(c.Records), float64(p.Records), false)
	tw.Flush()
	for _, period := range []struct {
		name string
		ex   map[string]aggregate.KindCount
	}{{"current", c.Excluded}, {"previous", p.Excluded}} {
		if len(period.ex) > 0 {
			fmt.Fprintf(w, "%s period ", period.name)
			printExcluded(w, period.ex, scope, true)
		}
	}
	fmt.Fprintln(w, "\ncurrent vs. the preceding equal-length period. "+notionalNote)
}

// printReport prints aggregated rows as a table. withTimes adds STARTED and
// LAST columns (each row's first and last record, as `sessions` needs: a
// UUID session id says nothing about when the session ran).
// printReport renders rows. nonVertex adds a NON-VERTEX column, for a scope
// that can include calls the Vertex cost does not cover; a row made only of
// such calls shows its cost as n/a, not as a Vertex cost of zero.
func printReport(w io.Writer, rows []aggregate.Row, withTimes, nonVertex bool) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	var trec, tpartial int
	var tprompt, tout, tthoughts, tcached, ttool, ttotal int64
	var tcost float64

	times := ""
	if withTimes {
		times = "STARTED\tLAST\t"
	}
	nvHead := ""
	if nonVertex {
		nvHead = "NON-VERTEX\t"
	}
	fmt.Fprintln(tw, "KEY\t"+times+"RECORDS\t"+nvHead+"PROMPT\tCACHED\tOUTPUT\tTHOUGHTS\tTOOL\tTOTAL\tCOST(USD)")
	var tnv int
	for _, r := range rows {
		trec += r.Records
		tpartial += r.PartialRecords
		tprompt += r.PromptTokens
		tout += r.OutputTokens
		tthoughts += r.ThoughtsTokens
		tcached += r.CachedTokens
		ttool += r.ToolPromptTokens
		ttotal += r.TotalTokens
		tcost += r.CostUSD
		mark := ""
		if r.PartialRecords > 0 {
			mark = "*"
		}
		if withTimes {
			times = tableTime(r.FirstRecord) + "\t" + tableTime(r.LastRecord) + "\t"
		}
		tnv += r.NonVertexRecords
		nv := ""
		if nonVertex {
			nv = fmt.Sprintf("%d\t", r.NonVertexRecords)
		}
		cost := fmt.Sprintf("$%.4f", r.CostUSD)
		if r.OnlyNonVertex() {
			cost = "n/a"
		}
		fmt.Fprintf(tw, "%s%s\t%s%d\t%s%d\t%d\t%d\t%d\t%d\t%d\t%s\n", r.Key, mark, times, r.Records, nv, r.PromptTokens, r.CachedTokens, r.OutputTokens, r.ThoughtsTokens, r.ToolPromptTokens, r.TotalTokens, cost)
	}
	if withTimes {
		times = "\t\t"
	}
	nv := ""
	if nonVertex {
		nv = fmt.Sprintf("%d\t", tnv)
	}
	tcostText := fmt.Sprintf("$%.4f", tcost)
	if trec > 0 && tnv == trec {
		tcostText = "n/a" // nothing in the table has a Vertex cost (design §2.7)
	}
	fmt.Fprintf(tw, "TOTAL\t%s%d\t%s%d\t%d\t%d\t%d\t%d\t%d\t%s\n", times, trec, nv, tprompt, tcached, tout, tthoughts, ttool, ttotal, tcostText)
	tw.Flush()
	if tpartial > 0 {
		fmt.Fprintf(w, "\n* %d record(s) come from pre-ADR-0057 transcripts (risk/compaction spend never recorded) — those buckets are a lower bound.\n", tpartial)
	}
	if nonVertex {
		fmt.Fprintln(w, "\nNON-VERTEX counts calls on a backend other than Vertex (e.g. a local OpenAI-compatible server): their tokens are shown, their cost is not computed (n/a when a row has nothing else).")
	}
	fmt.Fprintln(w, "\nCACHED is the share of PROMPT served from cache (not an addition). THOUGHTS bill at the output price. TOOL is built-in tool results (search grounding, URL context) fed back as input. "+notionalNote)
}

// tableTime shortens a Row bound (RFC 3339) to minute precision for the
// table; an empty bound (no timestamped record) prints as a dash.
func tableTime(rfc3339 string) string {
	if rfc3339 == "" {
		return "—"
	}
	if t, err := time.Parse(time.RFC3339, rfc3339); err == nil {
		return t.Format("2006-01-02 15:04")
	}
	return rfc3339
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// --- sessions ---

// sessionsDefaultSort is chronological: a session id has been a UUID since
// gem-agent v0.66.0 (ADR-0071), so key order is no longer time order.
const sessionsDefaultSort = "time"

func runSessions(args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	sortBy := fs.String("sort", sessionsDefaultSort, "sort rows: "+aggregate.SortValues)
	top := fs.Int("top", 0, "keep only the top N rows after sorting (0 = all; with the default time order that is the oldest N)")
	tz := fs.String("tz", "local", "timezone for STARTED / LAST and first_record / last_record: local | utc | an IANA name")
	backendKind := fs.String("backend-kind", "", "which calls to count: "+aggregate.ScopeValues+" (vertex, the default, is what the Vertex bill covers)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loc, err := resolveTZ(*tz)
	if err != nil {
		return err
	}
	scope, err := aggregate.ParseScope(*backendKind)
	if err != nil {
		return err
	}
	st, _, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	all, err := st.Query(store.Filter{})
	if err != nil {
		return err
	}
	recs, excluded := aggregate.Partition(all, scope)
	rows, err := aggregate.Aggregate(recs, []aggregate.Dimension{aggregate.BySession}, loc)
	if err != nil {
		return err
	}
	if err := aggregate.SortRows(rows, *sortBy); err != nil {
		return err
	}
	if *top > 0 && *top < len(rows) {
		rows = rows[:*top]
	}
	if *asJSON {
		return printJSON(rows)
	}
	printReport(os.Stdout, rows, true, scope != aggregate.ScopeVertex)
	printExcluded(os.Stdout, aggregate.Excluded(excluded), scope, true)
	return nil
}

// --- models ---

// schedulePeriod is one price period in `models --json`'s "schedule": the
// rates plus the instant they start, RFC 3339 with its offset, or "" for the
// open first period. Always written, never omitted (ADR-0001 §6).
type schedulePeriod struct {
	From string `json:"from"`
	pricing.Rates
}

// modelsJSON is the `models --json` document. "models" keeps its original
// shape — model → the rates in force at now — so existing readers see no
// change; "schedule" adds every period of every model.
func modelsJSON(tbl pricing.Table, now time.Time) map[string]any {
	schedule := make(map[string][]schedulePeriod, len(tbl))
	for m, ps := range tbl {
		out := make([]schedulePeriod, len(ps))
		for i, p := range ps {
			out[i] = schedulePeriod{Rates: p.Rates}
			if !p.From.IsZero() {
				out[i].From = p.From.Format(time.RFC3339)
			}
		}
		schedule[m] = out
	}
	return map[string]any{
		"verified_on": pricing.VerifiedOn,
		"models":      tbl.Current(now),
		"schedule":    schedule,
	}
}

func runModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	cf := registerConfigFlags(fs, false)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := cf.load()
	if err != nil {
		return err
	}
	tbl := pricingTable(cfg)
	now := time.Now()
	if *asJSON {
		return printJSON(modelsJSON(tbl, now))
	}
	printModels(os.Stdout, tbl, cfg, now)
	return nil
}

// printModels writes the rate table: one row per price period, with the
// instant each one starts. A model whose price changes over time has several
// rows, and the one in force now is starred.
func printModels(w io.Writer, tbl pricing.Table, cfg *config.Config, now time.Time) {
	overridden := map[string]bool{}
	for _, m := range cfg.OverriddenModels() {
		overridden[m] = true
	}
	names := make([]string, 0, len(tbl))
	for k := range tbl {
		names = append(names, k)
	}
	sort.Strings(names)

	starred := false
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tFROM\tINPUT/Mtok\tOUTPUT/Mtok\tCACHE-READ\tGROUNDING/req\tNON-GLOBAL\tSOURCE")
	for _, m := range names {
		src := "built-in"
		if overridden[m] {
			src = "config"
		}
		ps := tbl[m]
		inForce := 0
		for i, p := range ps {
			if !p.From.After(now) {
				inForce = i
			}
		}
		for i, p := range ps {
			from := "—"
			if !p.From.IsZero() {
				from = p.From.Format(time.RFC3339)
			}
			if len(ps) > 1 && i == inForce {
				from = "*" + from
				starred = true
			}
			r := p.Rates
			fmt.Fprintf(tw, "%s\t%s\t$%.2f\t$%.2f\t%gx\t$%.3f\t%gx\t%s\n", m, from, r.InputPerMTok, r.OutputPerMTok,
				r.CacheReadMultiplier, r.GroundingPerReq, r.NonGlobalMultiplier, src)
		}
	}
	tw.Flush()
	fmt.Fprintf(w, "\nRates USD per 1M tokens on the global endpoint (built-in table verified %s against the Vertex AI pricing page).\n", pricing.VerifiedOn)
	fmt.Fprintln(w, "OUTPUT covers answer and thinking tokens. CACHE-READ × input is the cached-prompt price. GROUNDING is added per web_search call.")
	fmt.Fprintln(w, "A call is priced at the row in force when it was made; FROM is when a price starts (— = from the beginning).")
	if starred {
		fmt.Fprintln(w, "* = in force now.")
	}
	for _, m := range cfg.FlattenedModels(pricing.Default()) {
		fmt.Fprintf(w, "Note: config sets %s's input/output price at every date, so its price change does not show in any cost.\n", m)
	}
	for _, a := range cfg.ShadowingAliases(pricing.Default()) {
		fmt.Fprintf(w, "Note: config key %s is its own entry (a price it does not set is $0), so calls recorded under that id do not follow %s's price change; key the override as %s.\n", a.Key, a.Model, a.Model)
	}
	fmt.Fprintln(w, "Override via config.toml [pricing.models], then run `reprice` to apply to stored history.")
}

// --- verify (transcript accounting check, straight from the files) ---

type verifyRow struct {
	Session           string `json:"session"`
	Runtime           string `json:"runtime"`
	Path              string `json:"path"`
	HeaderFound       bool   `json:"header_found"`
	Location          string `json:"location"`
	Records           int    `json:"records"`
	Legacy            int    `json:"legacy"`
	LegacySide        int    `json:"legacy_side"`
	Skipped           int    `json:"skipped"`
	ToolPromptDerived int    `json:"tool_prompt_derived"`
	ChecksumMismatch  int    `json:"checksum_mismatch"`
	// KindUnknown and LocationAssumed are ADR-0002's: records whose backend
	// kind could not be resolved (priced as Vertex), and Vertex records whose
	// region the transcript did not say (priced as global). Neither is a
	// failure.
	KindUnknown     int    `json:"kind_unknown"`
	LocationAssumed int    `json:"location_assumed"`
	NotRead         string `json:"not_read,omitempty"`
	Error           string `json:"error,omitempty"`
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	all := fs.Bool("all", false, "list every file, not just the ones with findings")
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := cf.load()
	if err != nil {
		return err
	}
	roots, err := cf.readRoots(cfg)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()

	var rows []verifyRow
	var totals verifyRow
	var partialFiles, mismatchFiles, fileCount int
	for _, root := range roots {
		files, err := collect.Discover(root.Path)
		if err != nil {
			return fmt.Errorf("%s sessions root: %w", root.Name, err)
		}
		for _, path := range files {
			row := verifyRow{Session: collect.SessionID(path), Runtime: root.Name, Path: path}
			if root.Skips(path) {
				row.NotRead = "skipped: key prefix" // named like nagent's keys (design §2.2)
				rows = append(rows, row)
				continue
			}
			fileCount++ // only the transcripts read count (design §5 item 4)
			hdr, err := collect.ReadHeader(path)
			if err == nil {
				row.HeaderFound = hdr.Found
				row.Location = hdr.Location
			}
			recs, st, perr := collect.ParseFile(path, root.Ref(path), host)
			if perr != nil {
				row.Error = perr.Error()
			}
			row.Records = len(recs)
			row.Legacy, row.LegacySide, row.Skipped, row.ChecksumMismatch = st.Legacy, st.LegacySide, st.Skipped, st.ChecksumMismatch
			row.ToolPromptDerived = st.ToolPromptDerived
			row.KindUnknown, row.LocationAssumed = st.KindUnknown, st.LocationAssumed
			totals.Records += row.Records
			totals.Legacy += row.Legacy
			totals.LegacySide += row.LegacySide
			totals.Skipped += row.Skipped
			totals.ToolPromptDerived += row.ToolPromptDerived
			totals.ChecksumMismatch += row.ChecksumMismatch
			totals.KindUnknown += row.KindUnknown
			totals.LocationAssumed += row.LocationAssumed
			if row.Legacy+row.LegacySide+row.Skipped > 0 {
				partialFiles++
			}
			if row.ChecksumMismatch > 0 {
				mismatchFiles++
			}
			rows = append(rows, row)
		}
	}
	// One empty root is a machine that runs one runtime; nothing read at all
	// is a misconfiguration (ADR-0002 decision 1; design §5 item 4). It fails
	// after the output, so a skipped file is still listed.
	var nothingRead error
	if fileCount == 0 {
		nothingRead = fmt.Errorf("no transcripts found under %s or %s (run gem-agent or nagent first, or point --sessions-root / --nagent-sessions-root at their sessions dirs)", roots[0].Path, roots[1].Path)
	}
	if *asJSON {
		if err := printJSON(map[string]any{
			"files":          rows,
			"total_files":    fileCount,
			"partial_files":  partialFiles,
			"mismatch_files": mismatchFiles,
			"totals":         totals,
		}); err != nil {
			return err
		}
		return nothingRead
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tRUNTIME\tHEADER\tLOCATION\tRECORDS\tLEGACY\tSIDE\tSKIPPED\tTOOL-DERIVED\tKIND-UNKNOWN\tLOC-ASSUMED\tCHECKSUM-NG\tNOTE")
	for _, r := range rows {
		finding := r.Legacy+r.LegacySide+r.Skipped+r.ToolPromptDerived+r.ChecksumMismatch+r.KindUnknown+r.LocationAssumed > 0 || r.Error != "" || r.NotRead != "" || !r.HeaderFound
		if !*all && !finding {
			continue
		}
		hdr := "ok"
		if !r.HeaderFound {
			hdr = "MISSING"
		}
		if r.NotRead != "" {
			hdr = "—"
		}
		note := r.Error
		if r.NotRead != "" {
			note = r.NotRead
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", r.Session, r.Runtime, hdr, orDash(r.Location), r.Records, r.Legacy, r.LegacySide, r.Skipped, r.ToolPromptDerived, r.KindUnknown, r.LocationAssumed, r.ChecksumMismatch, note)
	}
	fmt.Fprintf(tw, "TOTAL (%d files)\t\t\t\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d partial file(s)\n", fileCount, totals.Records, totals.Legacy, totals.LegacySide, totals.Skipped, totals.ToolPromptDerived, totals.KindUnknown, totals.LocationAssumed, totals.ChecksumMismatch, partialFiles)
	tw.Flush()
	fmt.Println("\nLEGACY = main-loop records written before gem-agent ADR-0057 (source/model filled from the header; risk/compaction spend was never recorded).")
	fmt.Println("SIDE = legacy side-call records taken as a lower bound; SKIPPED = legacy side-calls with no model to price.")
	fmt.Println("TOOL-DERIVED = records whose tool-result tokens (toolUsePromptTokenCount: search grounding, URL context) were present only inside total; the remainder is billed as input.")
	fmt.Println("KIND-UNKNOWN = records whose backend kind could not be resolved; they are priced as Vertex (counting too much is the safe side for a budget).")
	fmt.Println("LOC-ASSUMED = Vertex records whose region the transcript did not say (nagent records only main's); priced as global. Not a failure.")
	fmt.Println("CHECKSUM-NG = records where prompt + output + thoughts + tool prompt != total; any non-zero count means this build misreads the transcript.")
	if totals.ChecksumMismatch > 0 {
		return fmt.Errorf("%d record(s) failed the accounting checksum", totals.ChecksumMismatch)
	}
	return nothingRead
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// --- watch (near-real-time: poll + incremental ingest) ---

func runWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	intervalStr := fs.String("interval", "5s", "poll interval (e.g. 5s, 30s, 2m)")
	backendKind := fs.String("backend-kind", "", "which calls to count: "+aggregate.ScopeValues+" (vertex, the default, is what the Vertex bill covers)")
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	scope, err := aggregate.ParseScope(*backendKind)
	if err != nil {
		return err
	}
	interval, err := time.ParseDuration(*intervalStr)
	if err != nil || interval < time.Second {
		return fmt.Errorf("bad --interval %q (min 1s)", *intervalStr)
	}
	cfg, err := cf.load()
	if err != nil {
		return err
	}
	roots, err := cf.readRoots(cfg)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	st, dbPath, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	tbl := pricingTable(cfg)

	tick := func() (watchState, error) {
		res, err := ingest.Run(st, roots, tbl, host)
		if err != nil {
			return watchState{}, err
		}
		if err := rootErrors(res.RootErrors); err != nil {
			fmt.Fprintf(os.Stderr, "ingest: %v\n", err)
		}
		all, err := st.Query(store.Filter{})
		if err != nil {
			return watchState{}, err
		}
		return measureWatch(all, scope), nil
	}
	stamp := func() string { return time.Now().Format("15:04:05") }

	fmt.Printf("watching %s and %s (interval %s, Ctrl-C to stop) → %s\n", roots[0].Path, roots[1].Path, interval, dbPath)
	prev, err := tick()
	if err != nil {
		return err
	}
	fmt.Printf("[%s] %s\n", stamp(), watchBaseline(prev))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			fmt.Println("\nstopped.")
			return nil
		case <-ticker.C:
			cur, err := tick()
			if err != nil {
				fmt.Fprintf(os.Stderr, "ingest error: %v\n", err)
				continue
			}
			if line, ok := watchDelta(prev, cur); ok {
				fmt.Printf("[%s] %s\n", stamp(), line)
				prev = cur
			}
		}
	}
}

// watchState is what one watch tick measures: the in-scope records and cost,
// and what the scope left out (design §2.7, §5 item 1).
type watchState struct {
	Count    int
	Total    float64
	Excluded map[string]aggregate.KindCount
}

func measureWatch(all []model.PricedRecord, scope aggregate.Scope) watchState {
	in, out := aggregate.Partition(all, scope)
	st := watchState{Count: len(in), Excluded: aggregate.Excluded(out)}
	for _, r := range in {
		st.Total += r.Cost.ListPriceUSD
	}
	return st
}

func watchBaseline(s watchState) string {
	return fmt.Sprintf("baseline: %d records, total $%.2f%s", s.Count, s.Total, excludedSuffix(s.Excluded))
}

// watchDelta is the line for a tick that added records in scope or out of it;
// the count it reports is the in-scope one, the same scope as the total.
func watchDelta(prev, cur watchState) (string, bool) {
	n := cur.Count - prev.Count
	if n <= 0 && excludedRecords(cur.Excluded) == excludedRecords(prev.Excluded) {
		return "", false
	}
	return fmt.Sprintf("+%d rec (Δ$%.2f)   now: %d rec / $%.2f%s", n, cur.Total-prev.Total, cur.Count, cur.Total, excludedSuffix(cur.Excluded)), true
}

func excludedRecords(ex map[string]aggregate.KindCount) int {
	n := 0
	for _, c := range ex {
		n += c.Records
	}
	return n
}

// excludedSuffix names, per kind, the records the scope left out.
func excludedSuffix(ex map[string]aggregate.KindCount) string {
	if len(ex) == 0 {
		return ""
	}
	kinds := make([]string, 0, len(ex))
	for k := range ex {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	parts := make([]string, len(kinds))
	for i, k := range kinds {
		parts[i] = fmt.Sprintf("%s %d", k, ex[k].Records)
	}
	return "   (excluded: " + strings.Join(parts, ", ") + ")"
}

// --- daemon (register periodic ingest with the OS scheduler) ---

func runDaemon(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: gem-usage-lens daemon <install|uninstall|status> [flags]")
	}
	action, rest := args[0], args[1:]
	switch action {
	case "install":
		fs := flag.NewFlagSet("daemon install", flag.ExitOnError)
		intervalStr := fs.String("interval", "15m", "how often to ingest (e.g. 15m, 1h)")
		dryRun := fs.Bool("dry-run", false, "print the service config without installing")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		interval, err := time.ParseDuration(*intervalStr)
		if err != nil || interval < time.Minute {
			return fmt.Errorf("bad --interval %q (min 1m)", *intervalStr)
		}
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		if *dryRun {
			cfg, err := platform.RenderDaemonConfig(bin, int(interval.Seconds()))
			if err != nil {
				return err
			}
			fmt.Print(cfg)
			return nil
		}
		info, err := platform.InstallDaemon(bin, int(interval.Seconds()))
		if err != nil {
			return err
		}
		fmt.Printf("installed %s daemon '%s' — runs `ingest` every %s\n  config: %s\n", info.Kind, info.Label, interval, info.ConfigPath)
		return nil
	case "uninstall":
		info, err := platform.UninstallDaemon()
		if err != nil {
			return err
		}
		fmt.Printf("removed daemon '%s'\n  (%s)\n", info.Label, info.ConfigPath)
		return nil
	case "status":
		info, err := platform.DaemonStatus()
		if err != nil {
			return err
		}
		state := "not installed"
		if info.Loaded {
			state = "loaded (running periodically)"
		} else if fileExists(info.ConfigPath) {
			state = "installed but not loaded"
		}
		fmt.Printf("daemon '%s' (%s): %s\n  config: %s\n", info.Label, info.Kind, state, info.ConfigPath)
		return nil
	default:
		return fmt.Errorf("unknown daemon action %q (want install|uninstall|status)", action)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// --- doctor (diagnoses resolved paths) ---

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Report the config before anything else: if it fails to parse, that is
	// the finding, and every path below would be the un-overridden default.
	cfg, cfgPath, cfgFound, cfgErr := config.Load(*cf.path)
	roots, err := cf.roots(cfg)
	if err != nil {
		return err
	}
	data, _ := platform.DataDir()
	searchDirs, _ := platform.ConfigSearchPaths()

	fmt.Printf("gem-usage-lens doctor (%s/%s)\n\n", runtime.GOOS, runtime.GOARCH)

	fmt.Printf("config: %s\n", cfgPath)
	switch {
	case cfgErr != nil:
		fmt.Printf("  [INVALID] %v\n", cfgErr)
	case !cfgFound:
		fmt.Println("  [absent ] using built-in defaults (every setting is optional); searched:")
		for _, d := range searchDirs {
			fmt.Printf("           %s\n", filepath.Join(d, platform.ConfigFileName))
		}
	default:
		fmt.Println("  [loaded ]")
		if models := cfg.OverriddenModels(); len(models) > 0 {
			fmt.Printf("  price overrides: %s\n", strings.Join(models, ", "))
		}
		for _, m := range cfg.FlattenedModels(pricing.Default()) {
			fmt.Printf("  [note   ] %s: the override sets input/output at every date, so its price change does not show in any cost\n", m)
		}
		for _, a := range cfg.ShadowingAliases(pricing.Default()) {
			fmt.Printf("  [note   ] %s: its own entry (a price it does not set is $0), so calls under that id do not follow %s's price change; key the override as %s\n", a.Key, a.Model, a.Model)
		}
	}

	fmt.Println("\nsources:")
	var nagentIDs []string
	for _, r := range roots {
		files, derr := collect.Discover(r.Path)
		reportRoot(r, len(files), derr)
		skipped := 0
		for _, f := range files {
			if r.Skips(f) {
				skipped++
				continue
			}
			if r.Name == model.RuntimeNagent {
				nagentIDs = append(nagentIDs, collect.SessionID(f))
			}
		}
		if skipped > 0 {
			fmt.Printf("  [note   ] %d file(s) named like nagent's keys (%s…) under this root are not read\n", skipped, collect.NagentKeyPrefix)
		}
	}
	for _, env := range []string{platform.GemAgentStateDirEnv, platform.NagentStateDirEnv} {
		if v := os.Getenv(env); v != "" {
			fmt.Printf("           %s=%s\n", env, v)
		}
	}
	overlap := collect.CheckOverlap(roots[0], roots[1])
	if overlap != nil {
		fmt.Printf("  [OVERLAP] %v\n", overlap)
	}
	fmt.Printf("\ndata:   %s\n", data)
	if line := misIngestNote(filepath.Join(data, "usage.db"), nagentIDs); line != "" {
		fmt.Println(line)
	}
	fmt.Println("\n(the roots are overridable via config [sources] sessions_root / nagent_sessions_root and --sessions-root / --nagent-sessions-root)")

	if cfgErr != nil {
		return cfgErr
	}
	return overlap
}

// misIngestNote reports the gem-agent rows whose session ID is a nagent
// transcript's (ADR-0002 decision 3, as revised). The store is read, never
// opened for writing: asking does not migrate it (design §5 item 3). Not being
// able to ask is said, not taken for "none"; an absent store is not created.
func misIngestNote(dbPath string, nagentIDs []string) string {
	if len(nagentIDs) == 0 || !fileExists(dbPath) {
		return ""
	}
	n, err := store.CountGemAgentRowsBySessionReadOnly(dbPath, nagentIDs)
	if err != nil {
		return "  [note   ] could not check the store for nagent rows stored as gem-agent's: " + err.Error()
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("  [note   ] %d row(s) stored as gem-agent's belong to nagent sessions — ingested by a build that read one root at a time.\n", n) +
		"           They are priced as Vertex. To count them as nagent's, delete usage.db and ingest again."
}

// reportRoot prints one sessions root: its state, the path, where the path
// came from and how many transcripts it holds.
func reportRoot(r collect.Root, files int, discoverErr error) {
	status := "MISSING"
	if fi, err := os.Stat(r.Path); err == nil && fi.IsDir() {
		status = "ok"
	}
	fmt.Printf("  %-9s [%-7s] %s\n", r.Name, status, r.Path)
	fmt.Printf("            from %s; %d transcript(s)\n", r.Origin, files)
	if discoverErr != nil {
		fmt.Printf("            [ERROR  ] %v\n", discoverErr)
	}
}
