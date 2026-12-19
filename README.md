# gem-usage-lens

Token usage and cost analyzer for the session transcripts of
[gem-agent](https://github.com/nlink-jp/gem-agent) and
[nagent](https://github.com/nlink-jp/nagent) (Vertex AI Gemini).

Both runtimes write one accounting record per model call into their session
transcripts — prompt / output / thinking / cached token counts, the model, and
which part of the agent spent them. Both are read into one store, so a month
in which you used both has one budget, as it has one Vertex bill. Vertex AI never reports money, so
`gem-usage-lens` reads those records, applies the Vertex AI list price, keeps
the result in a local SQLite store, and reports it by day, session, project,
model and call source. It also tracks a **calendar-month budget** with a pace
forecast.

The counterpart of [claude-usage-lens](https://github.com/nlink-jp/claude-usage-lens).
A menu-bar app, [gem-usage-lens-gui](https://github.com/nlink-jp/gem-usage-lens-gui),
renders the same data.

> Costs are a Vertex AI **list-price equivalent** (notional), computed from the
> transcript's own token counts. They are not your bill: committed-use
> discounts, credits and rounding are not modelled. For the real invoice, use
> Cloud Billing.

> macOS releases are **Developer ID signed and Apple-notarized**. Linux and
> Windows binaries are unsigned and experimental.

## Install

Homebrew (macOS, Apple silicon):

```bash
brew install nlink-jp/tap/gem-usage-lens
```

Or download a release archive from the
[Releases](https://github.com/nlink-jp/gem-usage-lens/releases) page and put
the `gem-usage-lens` binary on your PATH.

Requirements: gem-agent's transcripts under `~/.local/state/gem-agent/sessions`
(or wherever `GEMAGENT_STATE_DIR` points), nagent's under
`~/.local/state/nagent/sessions` (or wherever `NAGENT_STATE_DIR` points), or
both. No credentials, no network.

## Quick start

```bash
gem-usage-lens doctor            # where transcripts, config and the store resolve
gem-usage-lens ingest            # load new/appended records (incremental, idempotent)
gem-usage-lens report --since 7d # last 7 days by day
gem-usage-lens budget --limit-usd 100
```

## Commands

| Command | What it does |
|---------|--------------|
| `ingest` | Read only the bytes appended since last time and upsert them into the store. Safe to run any time. |
| `report` | Aggregate the store. `--since` / `--until` / `--group-by` / `--source` / `--model` / `--project` / `--sort` / `--top` / `--dense` / `--summary` / `--compare` / `--backend-kind` / `--tz` / `--json`. |
| `budget` | Calendar-month budget state: used, remaining, warning state, pace forecast. `--limit-usd` / `--limit-tokens` / `--warn` / `--critical` / `--tz` / `--json`. |
| `sessions` | One row per session with its first and last model call, in chronological order (`--sort time` is the default, so `--top N` alone is the oldest N; `--sort cost --top 10` for the biggest). `--backend-kind` / `--tz` / `--json`. |
| `models` | The rate table — one row per price period, with the instant it starts — its verification date, and which entries come from your config. |
| `reprice` | Recompute stored costs after a rate change (config or a new build). `--dry-run` previews. |
| `verify` | Check every transcript's accounting checksum (`prompt + output + thoughts + tool prompt == total`) under both roots; list files written before gem-agent ADR-0057, and nagent calls whose region had to be assumed. Fails only when it read no transcript at all (files it skips are listed, not counted). |
| `doctor` | Show both resolved sessions roots (and where each came from), the config path (or every path searched) and the store path. |
| `watch` | Poll and ingest continuously, printing live cost deltas (`--interval 5s`, `--backend-kind`). |
| `mcp` | Serve the stored usage to an agent: a read-only MCP server over stdio. See [MCP server](#mcp-server). |
| `daemon` | `install` / `uninstall` / `status` a launchd job that runs `ingest` periodically (macOS). Install it from the installed binary (Homebrew / PATH), not a development build that gets rebuilt. |

`--since` accepts a date (`2026-09-01`), a datetime (`2026-09-01T09:00`),
RFC 3339, a relative range (`7d`), `today`, or `month` (the 1st of the current
month). `--until` takes the same forms and is included: a bare date, `today` and
`month` run to their end. Day and month boundaries follow `--tz` (local by default).

### Report

```
$ gem-usage-lens report --since 30d --group-by source
KEY                   RECORDS  PROMPT    CACHED    OUTPUT  THOUGHTS  TOOL   TOTAL     COST(USD)
main*                 924      93013003  75522739  331618  116003    0      93460624  $20.4605
risk                  102      117221    0         3151    15199     0      135571    $0.1567
web_fetch             3        1210      0         1820    0         9541   12571     $0.0149
web_search            5        257       0         2968    1947      0      5172      $0.1936
...
```

- **CACHED** is the share of PROMPT served from cache — not an addition.
- **THOUGHTS** are thinking tokens; they bill at the output price.
- **TOOL** is `toolUsePromptTokenCount`: the results of built-in tools (search
  grounding, URL context) fed back to the model as input. URL context's tool
  prompt (`web_fetch`) bills as input; what Google Search grounding fed back
  (`web_search`) is not charged, by the pricing page.
  gem-agent writes it as `tool_prompt` since v0.62.0; a transcript written
  before that omits the key, and `gem-usage-lens` derives it as the remainder
  of `total` (shown as `TOOL-DERIVED` by `verify`).
- **TOTAL** is prompt + output + thoughts + tool prompt, the total Vertex counts
  and the count a token budget measures (grounding's tool prompt is counted
  though not charged).
- A `*` marks buckets containing records from transcripts written before
  gem-agent ADR-0057 (2026-08-30). Those files never recorded risk and
  compaction spend, so their totals are a lower bound.
- `intake` is nagent's evaluator at intake: the calls a worker's child makes to
  judge a discovered task, per perspective, before it is taken (nagent design
  §15.7). It is priced and budgeted like any other call. nagent's measuring
  tool for those evaluators records the same source under the project
  `…/intakemeasure`, so `--group-by project --source intake` tells measuring
  from use.

`--summary` prints active days, daily average, peak day, a 30-day projection,
and — importantly — `unpriced_records`: calls stored at $0 because their model
was not in the rate table when ingested. See [Pricing](#pricing).

#### Vertex calls and the others

nagent can run a use on an OpenAI-compatible server (a profile of
`kind = "openai"`, usually a local LLM). Only **Vertex** calls are priced, so:

- `report`, `sessions`, `watch` and `budget` count Vertex calls by default.
  What they left out is always printed — `excluded: openai 21 call(s), …` under
  a table or the budget, for each period of `--compare`, beside `watch`'s
  counts, and as `excluded` in `--summary --json`, `budget --json` and
  `--compare --json` — never dropped silently.
- `--backend-kind openai|all` (on `report`, `sessions`, `watch`) shows the other
  calls too. Their tokens are counted; their cost is not computed. A
  `NON-VERTEX` column counts them, and a row made of them alone shows its cost
  as `n/a`. `budget` always measures Vertex calls: it watches the Vertex bill.
- A local model is never reported as unpriced, and never gets a Vertex price —
  even an id such as `google/gemma-…` that would match one once `google/` is
  stripped.
- `--group-by runtime`, `backend` and `backend_kind` break the totals down
  (gem-agent's calls name no backend and show as `(none)`).

A paid OpenAI-compatible service is not priced either: this tool measures the
Vertex bill, and the left-out calls are on screen.

**Regions.** Vertex prices regional endpoints at 1.1× the global one. nagent
records only the main profile's region, in the session header; a Vertex call on
another profile — a risk or summary call in a session whose main is local — or
any call after a resume has no recorded region. Such calls are priced as global
and counted as `location_assumed_records` in `--summary` (`LOC-ASSUMED` in
`verify`).

### Budget

```
$ gem-usage-lens budget --limit-usd 100
month:   2026-09-01 → 2026-10-01 (Local)   elapsed 7%
cost:    $1.60 used / $100.00 limit   2% used · $98.40 left (98%)   [normal]
         pace: on pace for $23.81 (24%) by the reset
tokens:  6.2M used (no limit set — pass --limit-usd/--limit-tokens or set [budget] in config.toml)
```

The window is the calendar month in `--tz`, resetting on the 1st at 00:00.
Both bases are reported: USD and billed tokens. The pace line extrapolates the
month linearly from what has elapsed; in the first 5% of the month it says
"too early" instead of projecting from a single session. Limits default from
`[budget]` in config.toml; flags override.

### MCP server

`gem-usage-lens mcp` lets an agent read the stored usage over stdio
([ADR-0003](docs/en/adr/0003-mcp-server.md)):

```bash
claude mcp add gem-usage-lens -- gem-usage-lens mcp
```

Or in a client's configuration — a desktop app may not search your shell's
`PATH`, so give the full path (`which gem-usage-lens`):

```json
{
  "mcpServers": {
    "gem-usage-lens": { "command": "/opt/homebrew/bin/gem-usage-lens", "args": ["mcp"] }
  }
}
```

| Tool | Answers |
|------|---------|
| `get_summary` | Totals of a period (default today), optionally beside the period before |
| `get_report` | A breakdown by hour / day / week / month / session / project / model / source / runtime / backend, a page at a time |
| `get_budget` | This month against the budget, with the forecast at the pace so far |
| `get_usage` | The manual: every argument, paging, the error table (not the usage itself) |

- **It only reads.** It never ingests, opens a transcript, writes a file or uses
  the network, and it works in a sandbox that forbids writing. Something else
  must keep the store current: the GUI, `watch`, or `daemon`. Every answer says
  when the last ingest was, with a note once it is over 30 minutes old.
- **A budget set in the GUI is not visible to it.** `get_budget` takes the limit
  from `[budget]` in `config.toml`, or from an amount you tell the agent.
- **Where the answers go.** An answer reaches the provider of the model your
  agent runs on. Answers hold **project paths and session ids**, with token
  counts and times — of calls to a local model too, when asked for, with the
  backend names you chose. Prompts and
  replies are not in the store, so they cannot be in an answer. Nothing changes
  unless you register the server.

## Pricing

Prices are USD per 1M tokens on the Vertex AI **global** endpoint, taken from
the official pricing page and stamped with the date they were verified
(`gem-usage-lens models` prints it). Per call:

```
(prompt − cached) × input  +  cached × input × 0.1  +  tool prompt × input  +  (output + thoughts) × output
+ $0.014 when the call is a web_search (Grounding with Google Search, $14 / 1,000 Grounding Queries),
  whose tool prompt is free ("Input tokens provided by Grounding with Google Search … are not charged")
× 1.1 when the session's location is not "global"
```

The cached-input factor is per model: 0.1 for the Gemini 3 models, 0.05 for
the Gemini 4 models — including Gemini Helium, a row of the pricing page's
Gemini 4 table though its id has no "4" (the `CACHE-READ` column of `models`).

Input is priced at the text / image / video rate. Gemini 3 Flash Preview and
Gemini 3.1 Flash-Lite list a higher input price for audio, which is not
modelled: gem-agent's usage records do not break input tokens down by modality.

Cache storage charges (explicit caching) and batch / priority tiers are not
modelled — gem-agent uses neither. Nor is a charge for writing to the cache:
the pricing page lists one for Gemini 4 Hydrogen, Gemini Helium and Gemini 4
Neon from 2027-01-12, and gem-agent's transcripts do not record cache-write
tokens.

Only calls that returned a response are counted: gem-agent writes a usage
record from the response it received. From 2026-11-13 the pricing page says a
Gemini 4 completion (Gemini Helium's too) longer than 32K tokens is charged for
its retrievable tokens even if the request ends in a client or server timeout —
such a charge appears on the invoice and not here. Grounding is billed per
Grounding Query and one prompt may issue several; the lens charges once per `web_search` call, so
that line is a lower bound. The 5,000 Grounding Queries per month at no charge
(aggregated across Gemini 3 and Gemini 4 models) are not modelled either — the
figure is the list price, not the invoice.

**Each call is priced at the rate in force when it was made.** A model's price
can change on a date — 4 Carbon and 4 Argon went from the promotional $2 / $10
to $4 / $20 on 2026-12-01, and Google lists 3.8 / 3.7 / 3.6 Flash at
$1.50 / $7.50 from 2027-01-01, up from the current introductory $0.75 / $3.75 —
so the table holds each model's prices as periods, each starting at an instant
(`models` shows a `FROM` column). The table states only prices in force: a
scheduled change is added once it has happened, as a new period starting at
midnight US Pacific Time on its date, and `reprice` then corrects the calls
made from that instant on without touching earlier ones. Until that update
ships, calls after a price change are recorded at the old price.

The promotional prices — the Flash models' introductory one, and 4 Carbon's and
4 Argon's through 2026-11-30 — are
"provided through 50% credits back on net spend" per the pricing page. The
table uses the promotional figure the page lists, so in Cloud Billing the
charge appears at the full price with the credit as a separate line, and the
lens matches the total after the credit.

A call is matched to the table by the model id gem-agent recorded, which is the
name in gem-agent's config. Forms Vertex accepts for the same model resolve to
it: a `-NNN` snapshot or `@<version>` suffix, and Google's publisher
qualification (`google/gemini-4-argon`, `publishers/google/models/…`). Reports
still group by the id as recorded.

A model missing from the table costs **$0**, and every surface says so:
`ingest` and `reprice` warn on stderr, `report --summary` counts
`unpriced_records` per model, and the GUI shows a badge. To fix without waiting
for a release, price the model in `config.toml` and run `reprice`:

```toml
[pricing.models."gemini-4-flash"]
input_per_mtok  = 1.0
output_per_mtok = 5.0
```

Only the fields you set are overridden; the rest inherit (cache multiplier 0.1,
grounding $0.014, non-global 1.1). Config has no dates: a field you set applies
at every date, so setting `input_per_mtok` or `output_per_mtok` on a model
whose price changes over time erases that change — `models` and `doctor` say
so. A key must be the model's own id: a snapshot alias such as
`gemini-3.7-flash-001` is a separate entry that starts from the standard
modifiers and $0 prices, not from the built-in model, and does not follow its
price changes — and so is a publisher-qualified key such as
`google/gemini-4-argon`; key the override as `gemini-4-argon`, which the
qualified id resolves to. `models` and `doctor` name such a key when the model
it resolves to has a price change, whatever fields it sets. See [config.example.toml](config.example.toml) for every field.

## Configuration

`config.toml` is looked for at, in order:

1. `$XDG_CONFIG_HOME/gem-usage-lens/config.toml` (when the variable is set)
2. `~/.config/gem-usage-lens/config.toml`
3. `~/Library/Application Support/gem-usage-lens/config.toml` (macOS)

Every setting is optional. Unknown keys are an error. Sections:
`[sources] sessions_root` (gem-agent's root) / `nagent_sessions_root`,
`[pricing.models."<id>"]`, `[budget]`. `doctor` prints which file loaded.
`nagent_sessions_root` is new in this version: an older `gem-usage-lens` stops
on it as an unknown key, so update every copy that reads the same config.

The store lives at `~/Library/Application Support/gem-usage-lens/usage.db` on
macOS (`$XDG_DATA_HOME/gem-usage-lens` elsewhere), owner-only. Rows are never
deleted by `ingest`, so history outlives the transcripts.

## Data source

| Item | Value |
|------|-------|
| gem-agent sessions root | `$GEMAGENT_STATE_DIR/sessions`, else `~/.local/state/gem-agent/sessions` (`--sessions-root`, `[sources] sessions_root`) |
| nagent sessions root | `$NAGENT_STATE_DIR/sessions`, else `~/.local/state/nagent/sessions` (`--nagent-sessions-root`, `[sources] nagent_sessions_root`) |
| Files | `**/*.jsonl` (one per session; a resume appends to the same file, `/clear` starts a new file — gem-agent ADR-0071, v0.66.0) |
| Records | `{"kind":"usage","data":{"source","model","prompt","output","thoughts","cached","total"}}` and the session header's `model` / `project` / `location`; nagent adds `purpose` / `backend` / `backend_kind` to each record and `uses` to the header |

Both roots are read on every run; a root that does not exist is skipped. The
two must not overlap — the same directory, or one inside the other — or one file
would be counted twice; `ingest`, `watch`, `verify` and `doctor` refuse that.

Records are keyed by file (relative to its sessions root) and byte offset —
nagent's with a `nagent:` prefix — so re-running `ingest` never double counts,
and the GUI, `watch` and the daemon can ingest concurrently. A line still being
written is left for the next run. Changing a sessions root re-keys its files:
delete `usage.db` afterwards rather than ingest the same transcripts twice.

A build before this version read one root at a time; pointed at nagent's root,
it stored nagent's calls as gem-agent's. `doctor` finds such rows by session ID,
reading the store read-only (it says so when it cannot read it); delete
`usage.db` and ingest again to count them as nagent's.

Some nagent transcripts have no header — its evaluator at intake (under the
project's `worker/`) and its measuring tool write only usage records. Their
project is taken from the `.project` marker in the transcript's directory, or,
under `worker/`, in the directory above. Rows a previous build stored from such
a file without a project are named by the next `ingest` (it prints how many);
a row that has a project is never changed, and a row whose transcript is gone
stays as it is.

Transcripts from gem-agent before v0.55 (ADR-0057, 2026-08-30) carry only main-loop rounds
without `source` / `model`; those are filled from the header and flagged
`partial`. `verify` lists them.

## JSON

`report --json`, `report --summary --json`, `budget --json`, `sessions --json`,
`models --json` and `verify --json` are stable machine-readable outputs; the
GUI consumes the first three. Every row carries `non_vertex_records` /
`non_vertex_tokens` (0 in the default scope), and the summary carries
`excluded` (kind → `{"records", "tokens"}`, `{}` when nothing was left out) and
`location_assumed_records`. `budget --json` and each period of
`report --compare --json` carry `excluded` too. All of them are written even at
zero. `models --json` has `models` (model → the rates
in force now) and `schedule` (model → every price period, each with `from`:
the RFC 3339 instant it starts, or `""` for the first period). Timestamps are RFC 3339 with whole seconds.
Every row carries `first_record` / `last_record` (the bucket's earliest and
latest model call, in the `--tz` location; `""` when no record in the bucket
had a timestamp, such as a `--dense` filler row); for a session row that is
when it ran, since a gem-agent session id is a UUID from v0.66.0 and no
longer encodes the start time. `--sort time` orders rows by `first_record`
and is refused together with `--dense` (a time series is already
chronological by key).

## Build

```bash
make build      # → dist/gem-usage-lens
make test
make vet        # host + linux + windows
```

## Documents

- [RFP (design)](docs/en/gem-usage-lens-rfp.md) · [日本語](docs/ja/gem-usage-lens-rfp.ja.md)
- [ADR-0002 — reading nagent's transcripts](docs/en/adr/0002-read-nagent-transcripts.md) · [日本語](docs/ja/adr/0002-read-nagent-transcripts.ja.md),
  and its [detailed design](docs/en/nagent-support-design.md) · [日本語](docs/ja/nagent-support-design.ja.md)
- [ADR-0003 — the MCP server](docs/en/adr/0003-mcp-server.md) · [日本語](docs/ja/adr/0003-mcp-server.ja.md)
- [gem-agent ADR-0057 — accounting records](https://github.com/nlink-jp/gem-agent/blob/main/docs/en/adr/0057-usage-accounting-records.md)

## License

MIT
