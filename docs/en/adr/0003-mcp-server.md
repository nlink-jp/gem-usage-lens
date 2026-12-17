# ADR-0003: Let an agent read the totals and the budget — the `mcp` subcommand

| Field | Value |
|-------|-------|
| Status | Accepted (2026-12-17) |
| Date | 2026-12-17 |
| Binds | gem-usage-lens |
| Decision makers | nlink-jp maintainers |
| Triggered by | A user request (2026-12-17): let an agent read usage, cost and the state of the budget |

## Context

The totals can be read only through the CLI's `--json` and the menu-bar GUI. An
agent needs shell access for that, and cannot choose how large an answer is.

Measured on the author's data (2026-12-17, v0.3.2, a 7.5 MB store):

| Call | Size |
|---|---|
| `budget --json` | 578 bytes |
| `report --summary --json` | 687 bytes |
| `report --since 30d --group-by day --json` | 4.8 KB |
| `report --since 30d --group-by day,project,model --json` | 14 KB |
| `sessions --json` (everything) | 220 KB |

The summary and the budget can be returned as they are. A breakdown needs pages.

Facts the design rests on:

- `store.Open` creates the directory and the store, extends the schema and
  changes modes. It cannot serve a program that only reads. `doctor` has a
  read-only opening of its own (`readOnlyURI`).
- The GUI (every minute), `watch` and `daemon` ingest. An ingest that finds
  nothing new records nothing, so **the store does not tell when the last ingest
  was**.
- **A budget set in the GUI is not visible to the CLI.** The GUI keeps the limits
  in its own settings and passes them to `budget` as flags. The author has one set
  in the GUI, and `budget --json` says `unset`. Left alone, the MCP answer would
  say the same.
- The steps of a report — filters, the range, the comparison with the period
  before, the budget — sit in `cmd`, mixed with reading flags and printing.

## Decision

### 1. An `mcp` subcommand in the existing binary

`gem-usage-lens mcp` speaks MCP over stdio. The protocol is nlink-jp/mcp's and
the tool conventions are nlink-jp/mcptool's (organization ADR-030, ADR-031). No
file changes hands, so there is no `work_dir` (organization ADR-021).

### 2. It only reads

The server opens the store read-only and touches no transcript. Ingesting,
`reprice` and `daemon` are not tools.

- Without a store it creates none and answers `no_data`.
- It opens as `readOnlyURI` does: with a `-wal` beside the store `mode=ro`, without
  one `mode=ro&immutable=1`. The latter makes no file beside the store and works in a
  sandbox that forbids writing.
- Where there is a `-wal` without a `-shm` (a copied pair, say), SQLite makes the
  `-shm`. The store itself does not change.
- A store that is a symlink is first resolved to the file it leads to. SQLite keeps
  the `-wal` beside that file; looking beside the link would miss the latest
  records, not yet in the store.
- After reading with `immutable`, it looks at the store's size, its modification
  time and the `-wal` again. If they changed, it drops the result and reads
  again; after three times it answers `store_unreadable`. So an ingest by the GUI
  at the same moment never turns a half-written state into an answer.
- An older store without a column it needs is not migrated: `store_outdated` asks
  for one `ingest`.
- The queries of one call run in one read transaction on one connection, waiting
  at most 5 seconds. When an `immutable` read fails, it reads again if the store
  changed, and answers `store_unreadable` if it did not.
- Only `get_budget` reads the configuration file (as the CLI's `budget` does), on
  every call.
- The store is opened and closed for each call. After `usage.db` is deleted and
  built again (the procedure in AGENTS.md), the server answers with the new content
  without a restart.

### 3. Every answer says how fresh the data is

Whenever `ingest.Run` ends without an error, it writes the time and the number of
files it skipped as unreadable (`FileErrors`) to a new one-row table,
`ingest_runs` — also when nothing was new. A run in which a root could not be read
(`RootErrors`) does not write that time. A root that does not exist is a product not in use,
and normal.

Every answer with totals carries `data`:

| Field | Meaning |
|---|---|
| `last_ingest_at` | The last time the store shows an ingest at work: the newest of `ingest_runs`, `ingest_state.updated_at` and `ingested_at`. `null` without any |
| `newest_record_at` | The time of the newest usage record in the store. `null` without one |
| `note` | Only when `last_ingest_at` is over 30 minutes old or `null`, or files were skipped. It says that recent calls **may** be missing, and how to ingest |

30 minutes is twice the default interval of `daemon` (15 minutes). `ingest_runs`
alone does not decide, because a GUI that bundles an older CLI may be the one that
ingests, and that does not update `ingest_runs`. There, `note` appears after a
while without new usage. A store without the table is not `store_outdated`; the
other two times answer.

New records also reach the store while an ingest is at work, in one that read only a
part, and in one that was cut short. The other two times would then advance, and
what was not read would look current. So every write of records also writes its time
to `stored_at` in `ingest_runs`, in the same transaction, and times up to that one do
not count. Only a run that read everything to the end says the store is current. What
an older CLI ingested leaves no `stored_at`; the next ingest takes it over as it
begins.

### 4. Four tools

All carry `readOnlyHint`. Times are RFC 3339 with an offset; amounts are rounded
to six decimals. An argument with a fixed set of values lists them in the schema
and is checked by the server as well. An `until` before `since`, or a `since` in
the future, is `invalid_arguments`, not a normal answer of zero.

**`get_usage`** — no arguments. The manual: arguments, answers, the error table.
The name is the organization's common one, but here it reads as "get the usage".
The first sentence of its description says that it is the manual and not the token
usage, which is `get_summary`.

**`get_summary`** — the totals of a period.

- Arguments: `since`, `until`, `tz`, `source`, `model`, `project`,
  `backend_kind`, `compare_previous`, with the meaning of `report`'s flags. `since`
  defaults to `today`. Everything stored is `all`.
- Answer: the fields of `report --summary --json`, the resolved period (`since` is
  `null` for `all`), and `data`. With `compare_previous`, also the totals of the
  equally long period right before; together with `since: "all"` that is
  `invalid_arguments`.

**`get_report`** — the rows of a breakdown.

- Arguments: the filters above, `group_by` (an array of the values of
  `report --group-by`, default `["day"]`), `sort` (as `report --sort`), `limit`
  (1–200, default 50) and `offset`. `since` defaults to `7d`.
- `group_by` holds at least one dimension, each once. A row has `keys` with the
  value of each dimension (`{"day": "2026-12-17", "project": "…"}`) and the fields
  of `report --json` except `key`. The CLI's `key` joins the values with `|`, which
  cannot be split again when a path holds one.
- `sort` defaults to `key` when the first dimension is a time, else to `cost`.
  Rows with the same value are ordered by `key`.
- Answer: `rows`, `total_rows`, `offset`, `next_offset` only when more follow,
  `totals` over every row and not just the page, the resolved period, `rows_id`
  and `data`. An `offset` past the end answers empty `rows`.
- **The data can change between pages.** The GUI ingests every minute, and `7d`
  moves with every call. The next page passes back the `since` and `until` of the
  first. `rows_id` is computed from all ordered rows; when it differs between
  pages the order changed, and the manual says to start over.

**`get_budget`** — where this month's budget stands.

- Arguments: `limit_usd`, `limit_tokens`, `tz`. A limit left out comes from
  `[budget]` in config.toml. 0 or less is `invalid_arguments`. Limits are arguments
  so that a user who set one only in the GUI can name the amount in conversation and
  ask.
- Answer: the fields of `budget --json` and `data`.
- Without a limit: what was used, `state: "unset"`, and a `hint` that **a budget
  set in the GUI is not visible here** and that `[budget]` in config.toml makes it
  visible. Not an error.

The default scope is Vertex, as in the CLI, and what was not counted is always in
`excluded` (ADR-0002). An answer with a cost carries
`cost_basis: "list_price_equivalent"`.

### 5. A bound on the answer

Besides `limit` on the rows, an answer over 256 KiB is not cut but refused with
`response_too_large`, which asks for a smaller `limit` or a narrower period. A
project path has no length limit.

### 6. Error codes

Beside mcptool's `invalid_arguments` and `internal_error` (no argument is
required, so `missing_argument` never comes):

| Code | When | What to do |
|---|---|---|
| `no_data` | There is no store | Start the GUI or run `ingest` |
| `store_outdated` | The store has an old shape | Run `ingest` once |
| `store_unreadable` | It cannot be opened or read, or writes kept overlapping | Check permissions and the sandbox, or call again |
| `config_invalid` | `get_budget` cannot read the configuration, or `warn_percent` exceeds `critical_percent` | Correct the entry the message names |
| `response_too_large` | §5 | Lower `limit` |

A test holds the manual's table and the code's constants to each other.

### 7. The same computation as the CLI

Filters, ranges, totals, comparison and budget move from `cmd` to `core/query`, which both
the CLI and the MCP server call. `internal/mcpserver` holds only the reading of
arguments, the shape of answers and the error codes.

The CLI's `--json` is a contract with the GUI and does not change.

### 8. Defects fixed along the way

What moves to `core/query` has known defects. Each is fixed in its own commit:

1. `--since=-5d` becomes a time in the future and reports zero records with
   success → an error.
2. The two periods of `--compare` both count the boundary second → the previous
   period starts and ends one second earlier, and is as long.
3. A source that exists but cannot be read (permissions) is taken for empty, with
   success → an error. Without this a run would be recorded as complete. An
   unreadable part below the root is skipped as before.

Seven more of the same kind turned up during the implementation and were fixed too:

4. A source that is itself a symlink was not entered and gave zero records → it is
   entered.
5. `--until today` ended at today's midnight and `--until month` on the 1st → they
   run to the end of the day and of the month, as a date written out does.
6. On Windows the store's path went to SQLite as `file://C:…`, where the drive
   reads as a host → a leading `/`. Not tried on a Windows machine; a test covers
   the form only.
7. A `config.toml` in a place this process may not look at was taken for absent →
   an error. `get_budget` would otherwise overlook a budget without a word.
8. At a pace far from the month's budget, the time of exhaustion overflowed: none on
   arm64, a time in the past on amd64 → it is compared with the month's end in
   seconds.
9. A date, or the start of a month, whose midnight daylight saving skips (Chile and
   others) was read as 23:00 of the day before → it begins at its first instant, the
   clock change (`core/calendar`).
10. Opening the store while another process read it did not wait and could fail with
   `database is locked` → the waiting time is set first.

## Where the information goes

The server does not communicate. But an answer passes through the agent to the
provider of the model it runs on, and holds **project paths and session ids** — of projects that ran
on local models alone, too, and, when asked by backend, the names the user gave them.
Prompts and conversations are not in the store and so never in an answer. The
README says so, and the user chooses whether to register the server.

## Order of work and completion

1. The fixes of §8 — each with a test that fails before it.
2. The move to `core/query` — the CLI's output on the same store is identical to
   the byte (standard output; argument errors lost the flag's name, since MCP
   shares them).
3. Reading read-only, and `ingest_runs` — the tests below pass.
4. The `mcp` subcommand and its tools — the tests below pass, and answers on real
   data match the CLI's `--json` (counts and tokens exactly, amounts to six
   decimals, times as the same instant).
5. READMEs (en, ja), CHANGELOG, AGENTS.md, with an example of registering. This
   English version is made from the approved Japanese one and goes into the same
   commit.
6. One independent verification of the implementation against this ADR, and one of
   the changes it causes. Then the release.

The main tests:

- Reading changes no byte of the store and adds no file beside it; it works in a
  directory that forbids writing; it does not miss records still in the `-wal`; it
  reads again when the store is rewritten midway.
- Paging reaches every row exactly once, and `totals` equals their sum. A record
  added between pages changes `rows_id`.
- `last_ingest_at` advances while only an older CLI ingests. It does not advance
  in a run that met an unreadable root.
- One server answers with the new content after the store was replaced between
  calls.
- Without a budget there is a `hint`; writing one to config.toml counts without a
  restart.
- `tooltest.ProbeMatrix` (old and new clients) and `SchemaContract`.

## Consequences

- nlink-jp/mcp and mcptool become dependencies.
- The GUI needs no change. Two things would be changes in its repository: bundling
  the new CLI (the `note` of §3 during idle hours goes away), and sharing the GUI's
  budget with config.toml (not asked for here).
- `mcp-tactics` does not list it: it has no bearing on what an investigated party
  can see (organization ADR-027).

## Alternatives considered

| Alternative | Why not |
|---|---|
| Ingest on every call, then answer | Fresh values without the GUI or the daemon. But the server would need to read the transcripts (whole conversations) and write the store, and would not work in a sandbox that forbids writing. It only reads, and says in the answer when the data is old |
| One new MCP server for all three lens tools | It would copy each tool's accounting rules from outside, and make users of one install all three |
| Let the agent run the CLI's `--json` in a shell | Possible today. It needs permission to run a shell, and nothing holds back a 220 KB answer |
| Return the CLI's `--json` as the tool's answer | It is bound by the contract with the GUI, so neither pages nor freshness could be added |
| Read the budget from the GUI's settings | It depends on how another app keeps its settings. config.toml is the shared place already |
