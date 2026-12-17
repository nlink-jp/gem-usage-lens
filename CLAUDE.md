# CLAUDE.md — gem-usage-lens

**Organization rules (mandatory): https://github.com/nlink-jp/.github/blob/main/CONVENTIONS.md**

## Project overview

util-series CLI that parses gem-agent and nagent session transcripts
(`~/.local/state/{gem-agent,nagent}/sessions/**/*.jsonl`, one `usage` record per
model call per gem-agent ADR-0057; both roots into one store per ADR-0002) to
collect token usage and compute a Vertex AI **list-price-equivalent** cost for
the Vertex calls (other backends are counted, never priced). Usage is accumulated in a durable SQLite store
and reported by day / session / project / model / call source, with a
calendar-month budget and pace forecast. The GUI (`gem-usage-lens-gui`) is a
thin front-end over this CLI's `--json`.

## Non-negotiable rules

- **Tests are mandatory** — write them with the implementation
- **Never `go build` directly** — always `make build` (outputs to `dist/`)
- **Docs in sync** — update `README.md` and `README.ja.md` together
- **Small, typed commits** — `feat:`, `fix:`, `test:`, `chore:`, `docs:`, `refactor:`
- **No PII / secrets committed** — never commit real transcripts or `usage.db`;
  test fixtures are synthetic

## Build & test

```sh
make build      # → dist/gem-usage-lens
make test       # or: go test ./...
make vet        # host + GOOS=windows + GOOS=linux
```

## Key decisions

- **Accounting = gem-agent ADR-0057**: thoughts bill as output, cached is a
  share of prompt, `prompt + output + thoughts + tool_prompt == total` is the checksum (tool_prompt is derived when gem-agent omits it).
- **Dedup by file + byte offset** (no message id exists); torn lines wait.
- **Store**: SQLite via `modernc.org/sqlite` (pure Go); rows outlive sources.
- **Prices per model, per field** (`core/pricing`), verified on a stated date,
  overridable in config, applied to history with `reprice`; unpriced models
  are surfaced everywhere.
- **Budget = calendar month**, computed only in `core/budget`; the GUI renders
  `budget --json`.

## Architecture

- `cmd/` — stdlib-flag dispatch (all commands implemented, tested)
- `core/model` — shared types · `core/collect` — discover / parse
- `core/pricing` + `core/cost` — rate table + pure cost engine
- `core/aggregate` — group-by / summary · `core/budget` — month window / forecast
- `core/store` — SQLite · `core/ingest` — orchestration
- `core/calendar` — when a date begins (never `time.Date(…, 0, 0, 0, 0, loc)`)
- `core/query` — ranges, filters, comparison, budget (CLI + MCP)
- `internal/mcpserver` — the read-only MCP tools (ADR-0003)
- `core/config` — strict TOML · `core/platform` — paths / launchd

## Design references

- [`docs/ja/gem-usage-lens-rfp.ja.md`](docs/ja/gem-usage-lens-rfp.ja.md) (primary)
- [`docs/en/gem-usage-lens-rfp.md`](docs/en/gem-usage-lens-rfp.md)
- ADR-0001 effective-dated prices:
  [`docs/en/adr/0001-effective-dated-pricing.md`](docs/en/adr/0001-effective-dated-pricing.md) /
  [`docs/ja/adr/0001-effective-dated-pricing.ja.md`](docs/ja/adr/0001-effective-dated-pricing.ja.md)
- ADR-0002 reading nagent's transcripts:
  [`docs/en/adr/0002-read-nagent-transcripts.md`](docs/en/adr/0002-read-nagent-transcripts.md) /
  [`docs/ja/adr/0002-read-nagent-transcripts.ja.md`](docs/ja/adr/0002-read-nagent-transcripts.ja.md)
  — detailed design and development plan:
  [`docs/en/nagent-support-design.md`](docs/en/nagent-support-design.md) /
  [`docs/ja/nagent-support-design.ja.md`](docs/ja/nagent-support-design.ja.md)
- ADR-0003 MCP server:
  [`docs/en/adr/0003-mcp-server.md`](docs/en/adr/0003-mcp-server.md) /
  [`docs/ja/adr/0003-mcp-server.ja.md`](docs/ja/adr/0003-mcp-server.ja.md)
- nagent's evaluator at intake (source `intake`, header-less transcripts):
  [`docs/en/intake-usage-design.md`](docs/en/intake-usage-design.md) /
  [`docs/ja/intake-usage-design.ja.md`](docs/ja/intake-usage-design.ja.md)

The RFPs are a dated record (2026-09-02). Their price figures — including
"Vertex grounding is $35 per 1,000" — are superseded; `core/pricing/table.go`
and CHANGELOG.md are current. So is their `<YYYYMMDD-HHMMSS>.jsonl` file name:
gem-agent ADR-0071 (v0.66.0) names sessions by UUID and opens a new transcript
on `/clear`; the parser never depended on the name.
