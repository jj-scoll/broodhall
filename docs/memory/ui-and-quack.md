# UI and Quack

The daemon serves two local interfaces. Both listen on `127.0.0.1` only, so other machines
cannot reach them.

## The UI

Open `http://127.0.0.1:9495/` in a browser while the daemon runs. It is a web page served by
the daemon itself, for browsing what memory has stored. If the port is busy, the daemon logs `memory ui: not serving` and continues.

The page has no login. On Linux the daemon looks up which user owns each connection and
answers only the user it runs as, and root. Programs running as you can read it, as they can
read the database files. **On macOS there is no such check: other users of the same Mac can
read everything the page shows while the daemon runs.** On WSL, connections that Linux cannot
attribute to a user, such as those from a Windows browser, are answered. Where `/proc/net/tcp` and
`/proc/net/tcp6` cannot be read (some containers and hardened kernels), there is no check
either: everyone who can reach the port is answered, and the daemon log says so.

The page works offline: it loads no fonts, scripts or images from the network. It follows your
system light or dark setting, and the Theme button in the header switches between system, light
and dark. It is read-only, and every stored string is shown as plain text.

| View | What it shows |
| --- | --- |
| Overview | Estimated cost, memories written today, memory size and the latest memories. |
| Stats | Daemon status and build (a Go pseudo-version that names the commit time and commit, not the release number), last ingest time, totals, database size, and a chart of memories per day by type or by project. |
| Memories | Full-text search with filters for project, type, date range and session. List view, or a timeline grouped by day. |
| Sessions | Each session with its summary, prompts, a link to its memories and the handoff it wrote. A forked session sits under its original, with a "Fork of" link; the original lists its forks. |
| Handoffs and work | Stored handoffs rendered from Markdown, whether each has been shown to a later session, and the work-state lists per project. |
| Observer | Queue counts, rejections and model calls. |
| Privacy | Bind address and database location. |

The filters are kept in the address after `#`, for example
`#/memory?q=duckdb&project=broodhall&type=bugfix,decision&from=2026-10-01&view=timeline`, so you can
bookmark a search. Dates are days in your browser's time zone.

Work state is stored per project, not per session, so the page shows it per project. A handoff is
linked to its session when the writer recorded a `session_id`, or when the file name is
`HANDOFF-<first 8 characters of the session id>.md` and that session exists.

The page reads these JSON endpoints, all `GET`: `/api/v1/health`, `stats`, `cost`, `observations`
(filters `q`, `project`, `type`, `session`, `from`, `to`, `tz_offset`), `observations/{id}`,
`facets`, `timeseries`, `system`, `handoffs`, `projects`, `sessions`, `sessions/{id}`,
`work-state`, `deliverables`, `observer`, `privacy` and the `events` stream.

## Quack

Quack is a DuckDB extension that serves a database over the network. The daemon uses it to
let a DuckDB client open the memory database while the daemon has it locked. It listens on
`127.0.0.1:9494` and needs a token. The token is the content of `quack.token` in the state
directory (`~/.local/share/memory/quack.token` by default). The daemon creates the file with
mode 0600 the first time it runs.

From a DuckDB shell with the `quack` extension available:

```sql
ATTACH 'quack:localhost:9494' AS q (TOKEN '<contents of quack.token>');
SHOW ALL TABLES;
```

Quack has no read-only mode, so the daemon adds its own check. It allows a statement only if
it starts with `SELECT`, `WITH`, `FROM`, `DESCRIBE`, `SHOW`, `SUMMARIZE` or `EXPLAIN` (or is
a bare `BEGIN`, `BEGIN TRANSACTION`, `BEGIN READ ONLY`, `BEGIN TRANSACTION READ ONLY`,
`COMMIT`, `ROLLBACK`, `ABORT` or `END`) and contains no word for a write, a schema change, a setting, a file read or an
extension. A query that merely mentions one of those words in a
string is refused too. Anything refused fails with `memory quack is read-only: statement
refused`.

The daemon also switches off DuckDB's external access once it has started, so a query cannot
read other files or URLs even if it gets past the word check. The database files are readable
by your user only.

Without the token, other programs cannot read the database through Quack. It does not protect
against programs running as you, which can read the token, the database files and the UI. Do
not copy it into scripts that you share. If the file is deleted or has the wrong permissions, the daemon
makes a new one at its next start.

If the port is busy, or the extension cannot load, the daemon logs `memory quack: not
serving` and continues without it. Everything else works.
