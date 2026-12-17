# gem-usage-lens MCP — manual

This server reports the token usage and cost of **gem-agent** and **nagent** on
this machine. It reads a local store that another program fills, and nothing
else: it never opens a transcript, writes a file or uses the network.

This page is the manual. The token usage is `get_summary` and `get_report`.

| Question | Tool |
|---|---|
| How much did I use today, this week, this month? | `get_summary` |
| Is that more than before? | `get_summary` with `compare_previous` |
| Which project, model, call source, session or day took it? | `get_report` |
| Will this month stay within the budget? | `get_budget` |

## What the costs are

Every cost is what the tokens cost at the **Vertex AI list price**
(`cost_basis: "list_price_equivalent"`). It is not the bill: credits,
commitments and negotiated prices are not in it. Say so when you report an
amount.

Only calls to Vertex have a cost. By default an answer counts those alone, and
`excluded` names what was left out per backend kind, with its records and
tokens — usually calls to a model on this machine. `backend_kind` widens it.

`unpriced_records` in a summary counts records stored at $0 because their model
had no price yet; `unpriced_models` names the models. `partial_records` counts
records of old transcripts that did not write everything down. With either, the
cost is too low.

## Is the data fresh?

Answers carry `data`:

- `last_ingest_at` — the last ingest the store shows, or `null`. One that was cut
  short, or left out or could not read one of the places it reads, does not count.
- `newest_record_at` — the newest usage record, or `null`.
- `note` — there only when recent usage **may** be missing: the last ingest is
  over 30 minutes old or unknown, or it skipped files. Pass it on to the user.

This server cannot ingest. The user starts gem-usage-lens-gui, runs
`gem-usage-lens ingest` once, or installs `gem-usage-lens daemon`.

## Tools

Unknown arguments and values outside a listed set are refused, not ignored.
An empty string counts as an argument left out.
Times are RFC 3339 with an offset.

### `get_usage`

This manual. No arguments. It needs no store.

### `get_summary`

Totals of one period. Arguments, all optional:

- `since` — `today` (default), `month` (the 1st of this month), `Nd` (N days
  back from now), `YYYY-MM-DD`, `YYYY-MM-DDTHH:MM`, RFC 3339, or `all` for
  everything stored.
- `until` — the same forms except `all`; included. A bare date, `today` and
  `month` run to their end. Default: now.
- `tz` — `local` (default), `utc` or an IANA name. It decides where days begin.
- `backend_kind` — `vertex` (default), `openai` (an OpenAI-compatible server,
  usually on this machine) or `all`.
- `source` — the kind of call, exact match: `main` is the agent's own turns,
  others are side calls such as `risk`, `compact` or `web_search`. The set is
  open: a name nobody used answers 0 records. `get_report` by `source` lists
  the ones there are.
- `model`, `project` — kept when the model id or the project path contains it.
- `compare_previous` — also total the equally long period right before. Not with
  `since: "all"`.

Answer: the period (`since` is `null` for `all`, `until`, `tz`), `first_day`,
`last_day`, `active_days`, `records`, the token counts, `total_usd`,
`daily_avg_usd` (per active day), `peak_day`, `peak_usd`, `projection_30d_usd`
(the daily average × 30), `excluded`, `unpriced_records`, `unpriced_models`,
`partial_records`, `location_assumed_records` (priced as the global region
because the transcript named none), `checksum_mismatches`, and `previous` when
asked for.

The token counts: `total_tokens` = `prompt_tokens` + `output_tokens` +
`thoughts_tokens` + `tool_prompt_tokens`. `cached_tokens` is the part of the
prompt served from the cache, not an addition. Thoughts bill as output.

### `get_report`

Rows of a breakdown. The arguments of `get_summary` except `compare_previous`,
with `since` defaulting to `7d`, and:

- `group_by` — one or more of `hour`, `day`, `week`, `month`, `session`,
  `project`, `model`, `source`, `runtime` (gem-agent or nagent), `backend` (the
  profile name), `backend_kind`, each once. Default `["day"]`.
- `sort` — `key` (ascending), `time` (by first record, oldest first), or `cost`,
  `prompt`, `output`, `thoughts`, `cached`, `tokens`, `records` (largest first).
  Default: `key` when the first `group_by` is a time, else `cost`.
- `limit` — rows per page, 1 to 200, default 50. `offset` — default 0.

Answer: `rows`, each with `keys` (the value of every dimension, e.g.
`{"day": "2026-12-17", "source": "main"}`), `records`, the token counts,
`cost_usd`, `partial_records`, `non_vertex_records` and `non_vertex_tokens` (the
part that has no cost), `first_record` and `last_record`; `total_rows`; `totals`
over **all** rows, not the page; `excluded`; `next_offset` when more rows
follow. A bucket without usage has no row. Where `non_vertex_records` equals
`records`, the cost is not zero but not computed.

**Next page.** Pass the `since`, `until` and `tz` of the first answer, the same
filters, `group_by` and `sort`, and `next_offset` as `offset`. (`since: "all"`
answers `null`: pass `all` again.) Compare `rows_id`: while it is the same, the
pages come from the same list. If it changed, usage was ingested in between and
a row may be missing or repeated — start over from the first page.

To find what cost most, sort by `cost` and read the first page.

### `get_budget`

This calendar month against a limit, for Vertex calls. Arguments, all optional:

- `limit_usd`, `limit_tokens` — the monthly limit, over 0. Left out, the one
  under `[budget]` in the user's config.toml counts.
- `tz` — where the month begins: `local` (default), `utc` or an IANA name.

Answer: `window_start`, `window_end` (= `next_reset`), `elapsed_fraction`, and
two bases, `cost` (dollars) and `tokens` (billed tokens), each with `limit`,
`used`, `remaining`, `percent`, `state` and `forecast`; `partial_records`,
`excluded`.

- `state` — `normal`, `warning` (80% by default), `critical` (95%), or `unset`
  when that basis has no limit.
- `forecast` — the month's end at the average pace so far: `projected`,
  `percent`, `exhaustion_at` (when the limit is reached, if before the reset),
  `state`. While `reliable` is `false` the month is too young: do not quote it.
- `hint` — there only when no limit was found at all. **A budget entered in
  gem-usage-lens-gui is not visible here.** Ask the user for the amount.

## Errors

A failed call answers `{"code", "message", "details"}`.

| `code` | When | What to do |
|---|---|---|
| `invalid_arguments` | An unknown argument, a wrong type, a value outside its set, a `since` in the future, or an `until` before `since`. `details.argument` names it. | Fix it and call again. |
| `no_data` | There is no store on this machine yet. | Ask the user to start gem-usage-lens-gui or run `gem-usage-lens ingest`. |
| `store_outdated` | An older version wrote the store. | Ask the user to run `gem-usage-lens ingest` once. |
| `store_unreadable` | The store cannot be opened or read, or kept changing while it was read. | Call again. If it stays, check the file's permissions and the sandbox this server runs in. |
| `config_invalid` | `get_budget` only: config.toml cannot be read, or holds a value that cannot be meant. | The message names the file and the entry; the user corrects it. The other tools still work. |
| `response_too_large` | The answer is over 256 KiB. | Pass a smaller `limit`, or narrow the period. |
| `internal_error` | A defect. | Report it with the message. |
