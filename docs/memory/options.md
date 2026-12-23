# Options

memory has no plugin options to configure. It reads a few environment variables and one
optional settings file. Set environment variables in the environment Claude Code runs in,
and restart Claude Code and the daemon (see below) for them to apply.

## The settings file

`~/.config/memory/settings.json`, or `$XDG_CONFIG_HOME/memory/settings.json`, or the path in
`MEMORY_SETTINGS`. The file is optional. A missing or unreadable file means all defaults. The
daemon reads the skip lists and the capture settings when it starts; the handoff age is read each time a session
starts.

```json
{
  "skip_tools": "skill,todowrite,askuserquestion",
  "skip_bash_patterns": "^(ls|pwd)( |$)",
  "handoff_max_age_hours": 72,
  "capture_tools": true,
  "capture_exclude_dirs": "~/clients,/work/private",
  "capture_names_only_dirs": "~/work"
}
```

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `skip_tools` | string, comma-separated | `listmcpresourcestool,slashcommand,skill,todowrite,askuserquestion` | Tool names that are never turned into notes and never sent to the model. Names match without regard to case. Your list replaces the default, it does not add to it. |
| `skip_bash_patterns` | string, one regular expression | empty | Bash and PowerShell commands that match are skipped. The command is matched with its spaces collapsed. A pattern that does not compile is ignored, with a line in the daemon log. |
| `handoff_max_age_hours` | number above 0 | `168` (7 days) | How old a handoff can be and still show at session start. |
| `capture_tools` | boolean | `true` | Set to `false` to keep only each tool's name, and whether it errored, in every session. No tool input or output is stored or sent, and those calls get no notes. Prompts are still kept. |
| `capture_exclude_dirs` | string, comma-separated, or a list | empty | Directories (absolute, `~` allowed). A session that runs in one of them, or under it, stores nothing from then on: no prompts, replies, tool calls, summaries or handoffs, and nothing is sent to the model. Write an absolute path or `~/...`. A relative path or `$HOME/...` is ignored, and a settings file that is not valid JSON is ignored as a whole: nothing is excluded then, and only the daemon log says so. See [Directory levels](privacy.md#directory-levels). |
| `capture_names_only_dirs` | string, comma-separated, or a list | empty | Directories. A tool call made in one of them, or under it, keeps only the tool name and the error flag, like `capture_tools: false`. Prompts, replies and summaries are still kept, masked. |

## Environment variables

| Variable | Default | Meaning |
| --- | --- | --- |
| `MEMORY_DIR` | `$XDG_DATA_HOME/memory`, else `~/.local/share/memory` | State directory: the database, the daemon log and the Quack token. |
| `MEMORY_EXT_DIR` | `<state directory>/ext` | Where the daemon finds the DuckDB extensions `fts`, `httpfs` and `quack`. The launcher sets this to the extensions that came with the download, so you rarely set it. |
| `MEMORY_CAPTURE_TOOLS` | unset | `0`, `false`, `no` or `off` turns `capture_tools` off; `1`, `true`, `yes` or `on` turns it on. Overrides the settings file. |
| `MEMORY_CAPTURE_EXCLUDE_DIRS` | unset | A `:`-separated list of directories, as `capture_exclude_dirs`. Replaces the settings file's list. |
| `MEMORY_CAPTURE_NAMES_ONLY_DIRS` | unset | A `:`-separated list of directories, as `capture_names_only_dirs`. Replaces the settings file's list. |
| `MEMORY_SETTINGS` | `~/.config/memory/settings.json` | Path of the settings file. |
| `MEMORY_LOOKUP_SHELL` | unset | Set to `1` to run the lookup before `Bash`, `Grep` and `Glob` too. It then needs the hook matcher to include them; the plugin's matcher is <code>Edit&#124;Write&#124;NotebookEdit</code>, so on its own this has no effect. |
| `MEMORY_OBSERVER_CONFIG_DIR` | unset | The Claude config directory (account) the observer and summary calls run as. Unset, they run as the account that started the daemon. Set it when you have several accounts and want every note written through one of them. |
| `MEMORY_CONFIG_DIRS` | unset | A `:`-separated list of Claude config directories. When set, the daemon reads `projects/` under exactly these instead of finding them itself. A relative path is ignored. |
| `CLAUDE_CONFIG_DIR` | `~/.claude` | The daemon reads transcripts from `projects/` under it, and under every other `~/.claude*` directory that has a `projects/`. |
| `CLAUDE_PROJECT_DIR` | the hook's working directory | Which project a hook or tool call belongs to. Claude Code sets it. |
| `XDG_RUNTIME_DIR` | set by your system | Holds `memory.sock`. The launcher falls back to a private directory under `$TMPDIR` when it is unset. |
| `XDG_DATA_HOME`, `XDG_CONFIG_HOME` | the XDG defaults | Used for the two default paths above. A relative value is ignored. |

The launcher script has seven more variables, mostly for testing a build: `MEMORY_BIN` (use
this program and skip the download), `MEMORY_RELEASE_URL` (download from here),
`MEMORY_HOOK_TIMEOUT` (seconds a hook may run, default 3; the lookup before an edit is bounded by
the program and by its 5 second entry in `hooks.json` instead), `MEMORY_NO_DAEMON=1` (do not start
the daemon), `MEMORY_HANDOVER_TIMEOUT` (seconds the launcher lets the handover from an older
daemon run, default 10), `MEMORY_MCP_WAIT` (seconds the MCP server waits for a first install, default
25) and `MEMORY_TRIAL_WAIT` (seconds a downloaded program has to answer `version`, default 60).

Two more rules need no setting: calls that read or write a credential file, and commands
whose output is a credential, are always kept without that content. See
[What is never kept](privacy.md#what-is-never-kept).

## Ports

The UI is on `127.0.0.1:9495` and Quack on `127.0.0.1:9494`. Both are fixed. If a port is
taken, the daemon logs it and carries on without that service. See
[UI and Quack](ui-and-quack.md).

## Changing a setting

The daemon starts at the first session and keeps running. A changed skip list or environment
variable applies after you stop it and start a new session:

```sh
pkill -f 'memory serve'
```

The daemon shuts down cleanly on that signal, and the next SessionStart starts a new one.

## Several accounts

There is one socket and one database file, so run only one daemon per state directory. A
second daemon on the same machine exits at once if it finds the socket held. That is fine
with several accounts (for example `~/.claude` and `~/.claude-work`): the daemon reads every
account's transcripts, whichever account started it.

The observer and summary calls run as the account that started the daemon, so one account's
tool calls can be sent to Claude through another account. To keep that fixed, set
`MEMORY_OBSERVER_CONFIG_DIR` to the account directory every note should go through, for
example `~/.claude-work`, in the `env` of each account's `settings.json`.

When the daemon starts, a transcript it has not seen before is read from the last time
memory read that account's directory, at most 24 hours back. So sessions that ran while
memory was not reading an account are caught up, back to that limit. A directory memory has
never read is read from the daemon's start, like a first install. The token usage behind
`memory cost` is read in full for each directory, once.

The daemon looks for the directories when it starts. A new `~/.claude*` account directory is
picked up at the next daemon start.
