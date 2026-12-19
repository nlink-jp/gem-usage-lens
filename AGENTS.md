# AGENTS.md — gem-usage-lens

## What this is

A util-series CLI that parses **gem-agent** and **nagent** session
transcripts (Vertex AI Gemini) — both roots on every run, into one store
(ADR-0002) — to collect token usage, price it at the Vertex AI list price,
accumulate it in a durable SQLite store, and report it by day / session /
project / model / call source, plus a calendar-month budget with a pace
forecast. The counterpart of `claude-usage-lens`, forked from its skeleton.
The menu-bar front-end is the separate `gem-usage-lens-gui` (SwiftUI), which
only calls this CLI's `--json` outputs.

Current state: every command works end-to-end on the author's real data
(`verify` reports 0 checksum mismatches): `ingest`, `reprice`, `report`,
`budget`, `sessions`, `models`, `verify`, `doctor`, `watch`, `daemon`,
`mcp` (read-only MCP server, ADR-0003).

## Build & test

```sh
make build      # → dist/gem-usage-lens  (NEVER `go build` directly)
make test       # go test ./...
make test-linux # same suite on Linux (container)
make vet        # go vet on host + GOOS=windows + GOOS=linux
make build-all  # cross-compile, CGO-free
make package    # archives + notarize the darwin zip
make vuln            # govulncheck over the build; `make package` runs it first and stops on a finding
make verify-release
```

Go 1.26+. No CGO, no external services, no network at runtime.

## Structure

```
main.go                 thin entry → cmd.Execute
cmd/                    stdlib-flag dispatch (cmd.go), commands.go, budget.go [tested]
core/
  model/                UsageRecord{Key, Source, Runtime, Backend, BackendKind, Location, LocationAssumed, Partial, Usage}; ResolveKind / ResolveLocation / Priced [tested]
  collect/              Root{Name, Path, KeyPrefix, Origin} + CheckOverlap; Discover, ReadHeader, ParseFrom (offset continuation, ParseState, legacy fill-in), MarkerProject [tested]
  pricing/              Rates + dated Periods + Default() + VerifiedOn + Lookup(model, at) / Known [tested]
  cost/                 pure cost engine [tested]
  aggregate/            Scope + Partition / group-by / dense / sort / Summary(+unpriced, partial, excluded, location_assumed) [tested]
  budget/               MonthWindow / Consume / Project / Build (pure) [tested]
  store/                SQLite (modernc.org/sqlite), record_key PK, ingest_state (+first_resumed), FillProject [tested]
  ingest/               collect → price → store [tested]
  config/               strict TOML: [sources] [pricing.models] [budget] [tested]
  calendar/             DayStart: a date's first instant, also where the clocks skip its midnight [tested]
  query/                what a question selects and computes: ranges, filters, scope, comparison, budget — shared by CLI and MCP [tested]
  platform/             DefaultRoots (gem-agent, nagent), config search paths, data dir, launchd [tested]
internal/mcpserver/     the MCP tools: argument reading, answer shapes, error codes, usage.md (the manual get_usage returns) [tested]
docs/{en,ja}/           RFP (canonical design; a dated record — its price figures are superseded by core/pricing + CHANGELOG, and its `<YYYYMMDD-HHMMSS>.jsonl` file names by gem-agent ADR-0071 UUIDs)
```

## Conventions & deliberate choices (gotchas)

- **Accounting rules come from gem-agent ADR-0057 and are pinned by tests.**
  `thoughts` bills at the output price; `cached` is a *share* of `prompt`
  (subtract it, never add it); `prompt + output + thoughts + tool_prompt ==
  total` is the checksum. `cost_test.go` pins each rule separately. If the sum
  ever fails on real data, this build misreads the transcript — `verify` exits 1.
- **`tool_prompt` is the bucket gem-agent writes only since v0.62.0 (ADR-0066).** The API defines
  `totalTokenCount` as prompt + candidates + tool_use_prompt + thoughts
  (genai `GenerateContentResponseUsageMetadata`); `toolUsePromptTokenCount`
  is the results of built-in tools (search grounding, URL context) fed back
  as input. v0.1.0 flagged such records as checksum failures. Since v0.1.1
  `Usage.WithDerivedToolPrompt` fills it from the remainder — exact, because
  it is the only unwritten bucket — at parse time and on every store read
  (`Query`, `Reprice`), billed at the input price — except on a `web_search`
  call, which enables Google Search alone: "Input tokens provided by Grounding
  with Google Search … are not charged" (pricing page), so `cost.Compute`
  prices its tool prompt at $0 (every such record read to 2026-12-19 had 0).
  A `tool_prompt` field in a
  future transcript is read as written. A total *below* the buckets stays a
  mismatch. Store column `tool_prompt_tokens` was added via `addedColumns`;
  `reprice` persists the derived value and the restored checksum verdict.
- **Dedup key = `<rel path>@<byte offset>`.** Records carry no message id.
  Transcripts are append-only and a resume appends to the same file, so the
  offset is stable. `ParseFrom` advances only past complete lines: a torn
  last line (gem-agent mid-write) is re-read next pass, never counted twice.
  The header is re-read on every incremental pass (legacy records take their
  model from it).
- **Legacy transcripts (before gem-agent v0.55 / 2026-08-30) are partial, and say so.** A
  `usage` record without `source` is a pre-0057 main-loop round: source=main,
  model from the header, `partial=true`. Their files never recorded risk /
  compaction spend. Legacy side-call records with a model (`summary_usage`)
  are taken as a lower bound; those without (`web_search` etc.) are counted
  as `skipped`, not guessed. The `partial` column flows to every report,
  `budget` and the GUI.
- **Prices are per model, per field — never constants in the engine.**
  `cache_read_multiplier`, `grounding_per_req`, `non_global_multiplier` sit on
  `Rates`; the engine reads the record's model's values. `VerifiedOn` is the
  date the table was checked against the pricing page, and the table carries
  **no scheduled future prices** (the page lists 2027 prices for 3.8 / 3.7 /
  3.6 Flash, and cache-write prices for 4 Hydrogen, Helium and 4 Neon from
  2027-01-12 — re-check at the next sync, don't pre-write; the cache-write charge also
  needs a token bucket gem-agent does not record).
  **A sync records what the page did not print** as well as what it did: when a
  row is missing (3 Flash Preview's Standard output row, 2026-11-13), say so in
  the `VerifiedOn` comment and the CHANGELOG rather than calling the table
  re-verified. Read the footnotes of the section too — they carry charges the
  table has no column for (failed long completions, from 2026-11-13). **Once a change has happened, APPEND
  it as a period — never overwrite the old price** (ADR-0001): a model maps to
  periods, each starting at a literal RFC 3339 instant (midnight US Pacific on the
  date, e.g. `2027-01-01T00:00:00-08:00`; whole seconds; never derived from a
  zone), and every pricing path uses the record's own `ts` — ingest and
  `reprice` alike — so `reprice` corrects the calls from the boundary on and
  leaves earlier history alone. Overwriting would make the next `reprice` apply
  the new price to all of history. The first appended periods are 4 Carbon's
  and 4 Argon's $4 / $20 from `2026-12-01T00:00:00-08:00`;
  `TestDefaultTableAgainstPricingPage` pins every period of every model, open
  first period included. `TestDefaultTableHoldsNoScheduledPrice` pins
  "no period starts after VerifiedOn"; `Validate` pins the period invariants.
  "Is this model priced" is `Known` (no time); config overrides have no dates
  and apply to every period (`FlattenedModels` names an exact key that erases
  a change by setting input/output; `ShadowingAliases` names an alias or
  publisher-qualified key over a changing model whatever it sets — such a key
  is its own $0-based entry and `Known` is true for it, so nothing else would
  say so). The GUI ingests with its **bundled** CLI, so a new period reaches its
  users only with a GUI release. Tiered models (3.1 Pro) are
  deliberately absent: a flat rate would under-count long prompts.
- **Region**: header `location` other than `global` → ×1.1. An empty location
  (pre-0057 header) is treated as global, not surcharged.
- **Grounding** is a per-request charge invisible in tokens: added once per
  `source=web_search` record. `web_fetch` (URL context) has no extra charge.
  The rate is the page's **Gemini 3 / Gemini 4** row ($14 per 1,000 Grounding Queries);
  the $35 row on the same page is Gemini 2.x — read the section heading, not
  the first "Grounding with Google Search" cell. Billing is per query and one
  prompt may issue several, so per-call is a lower bound; the 5,000 free
  queries per month are not modelled (list price, not invoice).
- **The recorded model id is the gem-agent config's name, verbatim** — the
  operator may write `google/gemini-4-argon` (Vertex expands it to
  `publishers/google/models/…`). `candidates` tries the exact id, then the
  `-NNN` / `@version`-stripped id, then both again with Google's publisher
  qualification removed (only `google`; another publisher stays unknown).
  Aggregation keeps the id as recorded. A new model family is not done until
  `doctor`/`reprice --dry-run` on real transcripts shows no unpriced id.
- **A model missing from the table costs $0, silently at the engine — never
  silently at the surface.** `ingest` / `reprice` warn on stderr;
  `report --summary` derives `unpriced_records` / `unpriced_models` from the
  stored rows alone (so "priced now, not yet repriced" is caught too); the
  map is never nil (`{}` in JSON — GUI contract). Fixing is two steps: price
  the model (config or table), then `reprice`, because ingest never re-reads
  consumed bytes.
- **Budget arithmetic lives here, once.** `core/budget` is pure and fully
  tested; `budget --json` is the GUI's only source of window / used / state /
  forecast. The GUI stores settings and passes them as flags — it does not
  recompute. Both bases (USD, billed tokens = `total`) are always in the
  payload; an unset limit reports `state: "unset"`. Timestamps are whole
  seconds (`Truncate`) so a plain ISO 8601 decoder reads them.
- **Config search: XDG → ~/.config → Application Support (macOS).** A config
  that exists but is silently unread is worse than none; `doctor` prints the
  path it loaded or every path it searched. Unknown keys are a hard error.
  Override fields are `*float64` so a partial override inherits.
- **Store rows are never deleted by ingest.** History outlives the source.
  Schema changes need an entry in `store.addedColumns` (idempotent ALTER on
  every Open) — `CREATE TABLE IF NOT EXISTS` won't add columns.
- **Two roots, read every run (ADR-0002).** gem-agent's and nagent's roots are
  resolved per runtime (flag > config > `<RUNTIME>_STATE_DIR` > default) and
  must not overlap (`collect.CheckOverlap`, symlinks and case included) —
  `ingest`, `watch`, `verify`, `doctor` refuse it. A missing root is skipped;
  one that exists and cannot be read is an error, and a symlinked one is entered.
- **A question is answered in `core/query`, once (ADR-0003 §7).** The CLI and the
  MCP server both call it. Put no filter, range rule or sum in `cmd` or
  `internal/mcpserver`: that is how the two start to disagree. The CLI's `--json`
  is the GUI's contract and does not follow the MCP answers, or they it.
- **`mcp` only reads.** `store.View` opens the store without creating or changing
  a file (`mode=ro` with a `-wal`, `immutable=1` without, then a second look that
  rereads if the file changed). Never use `store.Open` there: it creates the
  directory, migrates and changes modes. A new column the answers need goes into
  `view.go`'s `requiredColumns`, so that an old store says `store_outdated`.
- **Only a run without `RootErrors` writes `finished_at` in `ingest_runs`.**
  Anything else would claim the store is current when it is not. Freshness also
  takes the times of the offsets and the rows, because a GUI may bundle an older
  CLI that does not write the table. So a write that stamps one of those must
  carry `markStored` in its transaction: that tells this build's own rows, which
  prove nothing, from an older build's.
- **Only `model.Priced(kind)` decides pricing.** Vertex, `unknown` and `""`
  (pre-ADR-0002 rows) are priced, warned about and in the default scope;
  everything else (`openai`, local LLMs) is stored at $0, never "unpriced",
  never reaches the rate lookup (whose `google/` stripping would otherwise
  price a local `google/gemma-…`), and is reported in `excluded` /
  `non_vertex_*`. `budget` always uses the Vertex scope. What a scope leaves
  out is always shown (design §5): `excluded` in the summary, `budget --json`
  and each `--compare` period, a line under tables, a suffix on `watch` lines.
- **`doctor` never writes the store.** It counts mis-ingested rows through
  `store.CountGemAgentRowsBySessionReadOnly` (`mode=ro`, plus `immutable=1`
  when there is no `-wal`, so no `-shm`/`-wal` is left behind; no migration), and
  says when it could not read the store rather than reporting none.
- **nagent's region is main's only.** The header's `location` is the main
  profile's and is not rewritten on resume, so `ResolveLocation` uses it only
  for main's backend before the first `resumed` record; otherwise the call is
  priced global and `LocationAssumed`. The first resume's offset is stored in
  `ingest_state.first_resumed` because an incremental pass cannot see bytes an
  earlier pass read; nagent files with an unknown state are scanned once.
  nlink-jp/nagent#1 proposes a per-record `location`, which is read first.
- **The dedup key is root-relative.** nagent's keys carry `nagent:`;
  gem-agent's keep the old form (files under gem-agent's root whose names
  start with `nagent:` are not read). Changing a sessions root (flag, config
  or the state-dir variable) re-keys its files and a fresh ingest would double
  count; the documented remedy is deleting `usage.db`. Rows ingested as
  gem-agent's from nagent's root by a pre-ADR-0002 build are found by `doctor`
  (session-ID match). A session id + offset
  key would be root-independent, but ids written before gem-agent v0.66.0
  (timestamp form) are only unique per project dir; UUIDs (ADR-0071) are.
- **A session id says nothing about time since gem-agent v0.66.0** (UUID v4,
  ADR-0071), and `/clear` opens a new transcript, so one conversation can be
  two session rows. `Row.FirstRecord` / `LastRecord` carry the bounds;
  `sessions` sorts by `time` by default and prints STARTED / LAST. `report`
  keeps `key` order (its time buckets sort by key already).
- **A header-less transcript takes its project from `.project`.** nagent's
  evaluator at intake (source `intake`, under `projects/<p>/worker/`) and its
  measuring tool (project `…/intakemeasure`) write no `session` record, only
  `usage` (the evaluator also writes `intake` records naming entry and
  perspective, which are not usage and are skipped). `collect.MarkerProject`
  reads the marker beside the file, then — under `worker/` — the one above,
  as untrusted data (regular file via `Lstat`, opened `O_NONBLOCK` so a FIFO
  swapped in cannot hang ingest, then `SameFile`; ≤ 4 KiB; first line; UTF-8;
  no Cc / Cf / Zl / Zp character — `unsafeRune`). Any header that names no
  project takes the marker, gem-agent's too. `FileStats.ProjectFromMarker` is set on every
  pass, appended bytes or not, and ingest calls `store.FillProject`, which
  names that file's rows stored with `project = ''` (key range
  `[base@, baseA)` plus a digits-only GLOB) and writes only when one exists.
  Design: [docs/en/intake-usage-design.md](docs/en/intake-usage-design.md).
  `verify` still lists such files as `HEADER MISSING` — a listing, not a failure.
- **One record is one model call, except `agentic_file_search`**, which
  gem-agent logs as a single summed record for its child rounds: cost is
  linear so the money is right, but `records` under-counts calls there.
- **Concurrent ingests are safe** (WAL + `DO NOTHING`): the GUI's minute
  timer, `watch` and the daemon may all run. `daemon install` records
  `os.Executable()` — install it from the brew / PATH copy, not `dist/`.
- **`daemon` is launchd-only** (darwin build tag); other OSes get
  `ErrDaemonUnsupported` and a `watch` hint. gem-agent is macOS-only anyway.
- **`--version` and `version` print the same line** (the tap formula's test
  greps the flag). Pinned in `cmd_test.go`.
- **JSON contract with gem-usage-lens-gui**: `Row` (report), `Summary`
  (report --summary), `budget.Status`. Change these in lockstep with the
  GUI's `Models.swift`. Adding a key is additive (Swift `Codable` ignores
  unknown keys); renaming or removing one is not. ADR-0002 added
  `non_vertex_records` / `non_vertex_tokens` (Row), `excluded` /
  `location_assumed_records` (Summary) and `excluded` (budget.Status), all
  written always (nlink-jp/gem-usage-lens-gui#1).

## Testing strategy

- Unit tests use synthetic transcripts / rates (PII-free). `parse_test.go`
  covers the modern shape, the legacy shape, checksum mismatch, resume at an
  offset, a torn line, and a shrunk file.
- Real-data E2E before a release: `doctor` → `ingest` → `verify` →
  `report --summary` → `budget --json` on the author's transcripts. `verify`
  must report 0 checksum mismatches.

## Design reference

- [docs/ja/gem-usage-lens-rfp.ja.md](docs/ja/gem-usage-lens-rfp.ja.md) (primary)
- [docs/en/gem-usage-lens-rfp.md](docs/en/gem-usage-lens-rfp.md)
- ADR-0001 effective-dated prices:
  [en](docs/en/adr/0001-effective-dated-pricing.md) /
  [ja](docs/ja/adr/0001-effective-dated-pricing.ja.md)
- ADR-0002 reading nagent's transcripts:
  [en](docs/en/adr/0002-read-nagent-transcripts.md) /
  [ja](docs/ja/adr/0002-read-nagent-transcripts.ja.md)
  — detailed design and development plan:
  [en](docs/en/nagent-support-design.md) /
  [ja](docs/ja/nagent-support-design.ja.md)
- ADR-0003 MCP server:
  [en](docs/en/adr/0003-mcp-server.md) /
  [ja](docs/ja/adr/0003-mcp-server.ja.md)
- nagent's evaluator at intake (source `intake`, header-less transcripts):
  [en](docs/en/intake-usage-design.md) /
  [ja](docs/ja/intake-usage-design.ja.md)
- gem-agent ADR-0057 (accounting records) and ADR-0022 (`GEMAGENT_STATE_DIR`)
