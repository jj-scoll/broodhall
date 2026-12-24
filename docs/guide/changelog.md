# Changelog

guardrails, memory and context-guard share one version; see
[Versioning](updating.md#versioning). rtk is versioned in
[jj-scoll/rtk](https://github.com/jj-scoll/rtk). Each release's full notes are on
[GitHub Releases](https://github.com/jj-scoll/broodhall/releases).

## 1.12.18

- guardrails: `rtk ls`, `rtk grep`, `rtk proxy cat` or `timeout 5 stat` on a secret file no longer ask when the same command without `rtk` or `timeout` would not. They run, masked where they print the file. (#111)
- guardrails: `git grep`, also as `git -C DIR grep`, with `'*.tfvars'` or another protected name among its paths is masked instead of asking. (#111)
- guardrails: a secret captured from a file with `rtk proxy cat` and then printed now asks, as it does without `rtk`. (#111)

## 1.12.17

- guardrails: Python reading a local parquet file no longer prompts you straight away. Claude is sent to the duckdb CLI, whose output is masked, and you are asked only if it tries the same file from Python again. (#109)
- guardrails: an upload the guard cannot read yet (a file the same command makes, or piped stdin) goes back to Claude to write first and send next, instead of prompting you. (#109)
- guardrails: `ssh`, `scp` and `sftp` with `-i KEY` no longer ask, and neither does test text holding a fake secret written with `cat > FILE <<'EOF'`. (#109)
- guardrails: `allowed_email_domains` also takes your own phone number, and a list of numbers in a loop is no longer read as a phone number. (#109)
- guardrails: `gh repo edit --visibility public` now always asks first. (#109)

## 1.12.16

- memory: `search`, `timeline`, `get_observations`, `get_tool_uses`, the work-state tools, the `smart_` tools and the session start context now have broodhall's own output format: plain lines, types written as words instead of icons, 24-hour times and ISO dates. Tool names, arguments, IDs and stored data are unchanged. (#104)
- memory: `get_tool_uses` now says how much it cut or left out of a long, deep or wide input or output. (#104)
- memory: tool descriptions are rewritten, and now state the real `timeline` depth (10 on each side) and that `search` skips prompts unless asked. (#104)
- memory: `remask` (run through the plugin's `run.sh`) masks what is already stored again with today's masker, because records stored by older releases can still hold readable secrets. It first shows how many rows would change; `--yes` rewrites the database and keeps the old one, with the old text, in `backups/` until you delete it.
- guardrails, memory: text written right against a quoted secret, as in `password='abc'def`, is now masked with it.
- guardrails, memory: a quoted secret inside a `printf '...'` or `curl -d '...'` argument, behind an escaped single quote, or given to an environment variable in source code (`os.environ["DB_PASSWORD"] = "..."`, `setenv(...)`, `getenv` with a default) is now masked. (#103)
- guardrails, memory: masking text that holds thousands of different secrets is much faster; 1 MB with 36,000 of them went from 25 s to 1.5 s. (#103)
- memory: `forget` refuses a `memory.duckdb` that is a symlink. It used to replace the link, say that the text was removed, and leave it in the file the link pointed to.
- memory: when `forget` has replaced the database but the disk does not confirm it, it now still cleans the captured files, and no longer says that the database is unchanged.

## 1.12.15

- guardrails: the shell command a skill runs as it loads (Claude Code 2.1.332 and later), the url of a Monitor WebSocket watch, and the Artifact, SendUserFile and RemoteTrigger tools now go through the guards. (#102)
- guardrails: a tool call is now blocked, with a message saying what to do, when `pre-tool-use` cannot read the hook input. An unexpected type in a field the guard does not check no longer affects how the call is judged. (#102)
- guardrails: the `Read` guard and the config gate also block when they cannot read the hook input, and an unexpected type in an unrelated field no longer switches off the protected-secret-file block on `Read`. (#102)

## 1.12.14

- guardrails: `/guardrails:setup` offers its harmless demo of a block first, before it asks you anything. Its text about the `dd` guard is corrected: the guard blocks a `dd` that writes to something under `/dev/`, not every `dd`. (#98)
- guardrails: `guardrails team-init` prints the `claude plugin install` commands each teammate has to run. The settings file it writes turns the plugins on but does not install them, and [Roll out to a team](https://jj-scoll.github.io/broodhall/guide/team/) said otherwise. (#98)
- memory: the README and the docs home page say, before the install command, that memory sends tool calls and prompts to Anthropic, that this counts against your usage, that all your accounts share one database, and that the daemon keeps running for about ten minutes after an uninstall. There is also a [memory threat model](https://jj-scoll.github.io/broodhall/memory/threat-model/). (#98)
- docs: new pages on [how broodhall compares](https://jj-scoll.github.io/broodhall/guide/compare/) with Claude Code's own protections and other plugins, and on [where the plugins run](https://jj-scoll.github.io/broodhall/guide/where-it-runs/) and what an ask does when nobody can answer it. `SECURITY.md` says how to report a bypass privately. (#98)
- guardrails: `rg` or `grep -r` of named files or of a pipe, and plain `rg` in a tree whose only secret files are hidden, are no longer rewritten through the secret mask. (#98)
- guardrails: an upload of more than 4 MiB in one call asks, and so does a file too large to scan. (#98)
- guardrails: every MCP tool call is scanned for secrets, whatever the tool is called; email and phone asks stay with write tools. (#98)
- guardrails: `~/.claude.json` and a `.mcp.json` that holds a credential are protected secret files, and `git show REV:path` of a protected file asks. (#98)
- guardrails: asks on `git checkout -f`, `git switch --discard-changes`, `git push --mirror`, whole-tree `checkout`/`restore` under other spellings, and `git worktree remove --force` unless the worktree is proven to have nothing to lose. (#98)
- guardrails: asks before writes into `/etc/` or onto disks by `tee`, `cp`, `mv`, `install`, `sed -i`, `mkfs` and `wipefs -a`. (#98)
- guardrails: a session link in `gh pr merge` is blocked, and file or unit names such as `logo@2x.png` no longer ask as email addresses. (#98)
- guardrails: a script of several lines (Python, Node and the like) that writes a Claude Code settings file now asks, and one that writes the PII rules file is blocked. A command that asks is still masked when you approve it. (#98)
- guardrails: Claude now asks before changing guardrails' own installed files, writing a mod or a skills-directory plugin's hooks, or running `claude plugin install`, `disable` or `uninstall`. (#98)
- guardrails: a downloaded binary that is empty or does not start is no longer put into use, so the previous version keeps guarding; an installed binary that is empty is downloaded again. (#98)
- guardrails: the failed-install notice no longer says tool calls are blocked or guards are off while an older version is still guarding. (#98)
- guardrails: doctor warns when the plugin's `hooks.json` or `run.sh` differ from the release it came with. (#98)
- guardrails: a config-gate warning no longer blocks the change it was meant to allow, and the reasons for a warning or a blocked rule change show in one session's receipt. (#98)
- guardrails: the receipt says so when Claude Code compacted a session before the handoff gate's threshold was reached. (#98)
- memory: a downloaded binary that does not start is not installed, and the lookup before each edit starts far fewer processes. (#98)
- context-guard: an empty guardrails binary is skipped. (#98)
- guardrails, memory: a downloaded binary has 60 seconds to answer `version` before the install fails, and extraction no longer restores the archive's owner. (#98)
- guardrails: the compaction notice ignores entries with no token usage, so an API error no longer reads as 0 tokens. (#98)
- memory: when the daemon cannot be reached, the session says why, and the reason is kept beside the data. (#98)
- memory: the daemon stops about ten minutes after you disable or uninstall the plugin. (#98)
- memory: after a long outage you are told how many older sessions were not read. (#98)
- memory: `forget` (run through the plugin's `run.sh`) removes a session, a project or a piece of text, after showing what it will remove. Run by hand, it and `backup` and `restore` have no time limit. (#98)
- memory: notes, summaries, to-dos and saved memories are backed up daily; `restore` adds them back. (#98)
- memory: to-dos and facts record the session and project they were written from. (#98)
- memory: on Linux, the web page on port 9495 answers only your own user. (#98)
- memory: the database files are readable by you only, and a query can read only the database. (#98)
- memory: facts in the start block are listed newest first, the ones that do not fit are named, and saving a fact says when it will not show. (#98)
- memory: open items and lists whose pull requests have merged into origin's default branch, as your checkout last saw it, are marked "PR merged, close?". Nothing is closed for you. (#98)
- memory: a handoff now says how many commits, and which of its pull requests, landed since it was written. (#98)
- memory: the note before an edit leaves out the current session's own notes and puts decisions and bug fixes first. (#98)
- memory: a subagent's report is now recorded as a note, not only the brief it was given. (#98)
- memory: a default search shows matching session summaries, not only observations. (#98)
- memory: the start block shows one summary per session. (#98)
- memory: the start block says its entries are stored content, not instructions. (#98)
- memory: recording a work product in a temporary directory warns that it will not last. (#98)
- memory: `memory cost` prices Opus 5.6, Sonnet 5.6, Fable 5.2 and Mythos 5.2, names newer models as unpriced, and shows observer cost on its own. (#98)

## 1.12.13

- memory: the parts adapted from claude-mem (Apache-2.0) are now credited. A new `NOTICE` lists them, with NVIDIA NemoClaw and gitleaks for the secret scanner, and the licence texts are in `LICENSES/`. (#96)
- guardrails, memory: the release archives now also hold `LICENSE`, `NOTICE` and `LICENSES/`. (#96)

## 1.12.12

- memory: captured prompts, replies and tool calls are masked with the same rules as guardrails, including the gitleaks rules and passwords in URLs. Rows stored by earlier versions are not masked again. (#95)
- memory: `capture_exclude_dirs` now keeps its promise: nothing from a session that runs in a listed directory is stored or sent to the model (prompts, replies, tool calls, usage, summaries, handoffs, imports). Before, it dropped only tool input and output. If you list directories there, you no longer get prompts or summaries for them; move them to the new `capture_names_only_dirs` to keep the old behaviour. (#95)
- memory: `work_state_write` masks a value by its key (`{"password": "..."}` was stored as written) and masks secrets in key and list names. (#95)
- guardrails, memory: the credential in an `Authorization` or `X-Api-Key` header and the value of a flag such as `--api-key` in a JSON `args` array are masked, as in an MCP server entry. `--api-version=2` and `--token-limit=4000` are no longer masked when the value is a plain number. (#95)
- guardrails, memory: also masked are `--token value`, `Cookie` values and `..._PAT` / `..._BOT` variables. Where a line is JSON, a secret in a URL query, a field or a `--flag=value` no longer takes the rest of the line with it. (#95)
- memory: listing a directory also drops the tool calls and summaries already queued for it. (#95)
- guardrails, memory: values of the one-word keys `APIKEY`, `ACCESSKEY` and `SECRETKEY` are masked, and a header value holding an escaped quote is masked whole. (#95)
- guardrails, memory: text inside JSON, such as the content of a file that a tool call writes, is masked by the same rules as plain text. The checks on commands and outgoing data read it the same way. (#95)

## 1.12.11

- guardrails and memory: the programs are built with Go 1.27.5, which fixes four standard-library security advisories they could reach. (#94)
- Releases carry their signed build provenance as `provenance.intoto.jsonl`, so a download can be checked against it. (#94)

## 1.12.10

- guardrails: masked secret-file reads now hide the password in `scheme://user:pass@host` and `scheme://:pass@host` URLs (shown as `[url-password:tag]`; scheme, user and host stay readable). A recursive `grep`, `rg` or `git grep` of a directory that holds a `.env`, `*.tfvars` or other file protected by name is now masked line by line for the lines that come from those files, instead of printing their values.
- memory: a second memory daemon no longer shares the Quack port (9494) with a running one; if the port is already held, Quack is skipped with a "not serving: port ... already in use" log line and the daemon keeps running.

## 1.12.9

- guardrails: a secret captured from a protected file with `T=$(...)` now asks before the variable is echoed, printed, written with `tee` or `cat`, or redirected to a file; passing it to the tool that uses it (`PGPASSWORD=$T psql`) still works, and the ASK hint no longer presents capture as an alternative to confirming.

## 1.12.8

- memory: search hits, `read_session` headers, timeline entries and session summaries in the start-of-session context now show the year ("Mar 2, 2026, 9:10 AM"), so Claude no longer guesses the year of an older session. On the date questions of the LoCoMo benchmark this raised accuracy from 64% to 76%. That is the one question type this change targets, on chat transcripts and not coding sessions. It is not a measure of memory's recall overall, which we have not published.

## 1.12.7

- guardrails: when the handoff writer's `claude -p` call fails, its log line now names the failure (`subtype`, `terminal_reason`, `errors`, `result`) instead of a cut of the JSON that ended inside `usage`. (#86)

## 1.12.6

- guardrails: the Bash guards read a command as the shell will run it, so respelling no longer
  slips past them. `\rm`, `r''m`, line continuations, `c=rm; "$c"`, `$'\x72\x6d'`,
  `"$(printf ...)"`, `{rm,-rf,~}`, `${IFS}`, a function the line defines, code piped or
  sourced into a shell (`printf ... | sh`, `base64 -d | sh`, `source <(...)`), the shell
  commands of `python -c` and `perl -e` one-liners, and paths such as `/home/../home/you` or
  `/hom[e]/you` all get the plain command's answer. A command name or piped code only known at
  run time asks (`dynamic-command`, `opaque-shell`). See [Bash core](../guardrails/bash-core.md). (#85)
- guardrails: `git push origin +main` blocks like `--force`; recursive `chmod` of a protected
  target blocks with any mode, not only `777`; `dd` blocks only when it writes to a device
  (`of=/dev/...`), so `dd if=/dev/zero of=disk.img` passes. (#85)
- guardrails: new asks, with no switch: `terraform`/`tofu`/`terragrunt destroy` and
  `apply -destroy` (`iac-destroy`, which replaces the plan note for a destroy),
  `aws s3 rm --recursive` and `s3 rb --force` (`s3-rm`), `find -delete` and `find -exec rm`
  (`find-delete`). `git push --delete` and `git push origin :branch` ask under the `git`
  family (`git-push-delete`). (#85)
- guardrails: commands that only look destructive pass. `git push --dry-run` (`-n`) with `+ref`,
  `--force`, `--delete` or `:ref`; `--help` or `--version` on `chmod`, `chown` and `rm`, and
  `-h`, `-help` or `--help` on `terraform` and `tofu` `destroy`; `bash -n`, `sh -n` and `zsh -n`, which
  parse and run nothing; and `find ... -delete` or `-exec rm` on a start path the `rm` rule
  allows (`find ./dist -delete`), which asks only where `rm -rf` of that path blocks. (#85)

## 1.12.5

- memory: a daemon that exits or fails to start no longer deletes the socket of another daemon
  that has since bound the same path, which left a running daemon unreachable (every client got
  "no such file"). The socket is removed on shutdown only while it is still the one that
  daemon created, and a start-up dial that times out against a busy daemon is reported as "cannot
  verify" instead of being treated as a stale socket and removed.
- memory: `get_tool_uses` prints a nested object or list on the lines below its key, indented,
  instead of running the first child onto the key's line.
- memory: `get_tool_uses` shows a payload with text after its closing brace or bracket
  (`{"a":1} extra`) as plain text, as it already did for trailing JSON.

## 1.12.4

- No user-facing changes; see the [release notes](https://github.com/jj-scoll/broodhall/releases/tag/v1.12.4).

## 1.12.3

- guardrails, memory: no change in behavior; the Python-compatible text helpers and the container-run parser both binaries carried as identical copies now live in `internal/pytext` and `internal/container`.

## 1.12.2

- guardrails: the new [`ecs_export`](../guardrails/options.md#ecs_export) option, off by
  default, also writes each guard decision as one Elastic Common Schema JSON line to
  `~/.local/state/guardrails/events.ecs.jsonl` (or
  [`ecs_export_path`](../guardrails/options.md#ecs_export_path)), so a SIEM agent such as
  Wazuh can ship it. An event holds the kind, the rule id, the session id, the host, the user
  and the binary version. It never holds command text, paths or values. (#77)
- guardrails: `GUARDRAILS_WRITER_CONFIG_DIR` picks the account the handoff writer's `claude -p`
  calls run as, whichever account the session is on, as `MEMORY_OBSERVER_CONFIG_DIR` does for
  the memory observer. See [Write handoff](../guardrails/write-handoff.md#login-model-and-cost).

## 1.12.1

- guardrails: a [threat model](../reference/threat-model.md) maps threats T01 to T16 to the
  OWASP Top 10 for LLM Applications (2025) and MITRE ATLAS, names the guard for each, and
  lists the bypasses left open on purpose. Tests check the document against the code. (#72)
- guardrails: the [egress guard](../guardrails/egress.md) also scans WebFetch URLs for
  secrets, outside email addresses and phone numbers, and WebSearch queries for secrets.
  (#72)
- guardrails: a `-v` that belongs to the wrapped command, as in `command docker run -v …` or
  `command rm -rf -v /`, no longer makes the line look like a `command -v` lookup, so the
  guards check the command inside. A shell function declaration with no name no longer
  crashes the parser. Fuzz tests found both. (#72)
- Release: every release asset has a signed SLSA build provenance attestation. Check one with
  `gh attestation verify <file> --repo jj-scoll/broodhall`; see
  [Release](../reference/release.md). (#72)
- Docs: an [architecture](../reference/architecture.md) diagram, a
  [testing](../reference/testing.md) page and a coverage badge. (#72)

## 1.12.0

- memory: raw search over past sessions, with no tokens spent. Prompts, Claude's replies, tool
  inputs and file paths are indexed. `search` takes `source: "raw"`, `branch` and `model`, and
  falls back to raw search when no note matches. A new MCP tool, `read_session`, returns a
  masked conversation in order. (#71)
- memory: stricter capture rules. A call that reads a credential file or runs a credential
  command (`gh auth token`, `kubectl get secret`, …) is kept without its output.
  `capture_exclude_dirs` and `capture_tools=false` keep only the tool name. The rules apply
  to what is stored and to what is sent to the observer; see [Options](../memory/options.md).
  (#71)
- memory: `memory resume` finds a session across every config directory and prints the
  command to resume it (`--fork` to fork it). Forks are grouped under their original session
  in the CLI and the UI. (#71)
- memory: `memory import` reads past transcripts in the background through the same masking
  and capture rules, without running `claude` or queueing summaries. Running it again adds only
  what is new. (#71)

## 1.11.1

- guardrails: the gitleaks rules run from vendored data on a small built-in detector instead
  of the gitleaks library. Detections are unchanged, `pre-tool-use` is back to about 5 ms p50
  from about 27 ms, and the binary is 30% smaller. (#70)

## 1.11.0

- guardrails: `.env` and `.env.*` (except `.example`, `.sample` and `.template`), `.npmrc`,
  `.pypirc`, `.git-credentials`, `*.tfvars` and `*.pem` are
  [protected](../guardrails/secret-files.md) by name in any directory. `~/.kube/config` and
  the gcloud credential files are added to the home list. (#69)
- guardrails: secret-value detection also runs the gitleaks v8.30.1 default rules, except
  `generic-api-key`. (#69)
- guardrails: a re-issued masked read through guardrails' own `redact --secrets` wrapper no
  longer asks. (#69)
- memory: an older running daemon is asked to stop and the new one takes over after an
  update. `memory gc` removes old version directories. After the first update to this version,
  restart the old daemon once by hand. (#69)
- memory: projects are keyed by their normalised `origin` URL, falling back to the directory
  name. Notes under an old key are mapped to the new one when every recorded session sits
  inside the repository. (#69)
- Release: each release commits its assets' checksums into the plugins, and the launchers
  refuse a download that does not match. (#69)

## 1.10.8

- The rtk plugin is pinned to a commit in the marketplace instead of following `develop`.
  (#68)

## 1.10.7

- guardrails: the [PII guard](../guardrails/pii.md) runs `psql` with `--html`, so each result
  is its own table and is masked under its own column names, even when two results have the
  same number of columns. `-o`/`--output` keep the format the user asked for. (#67)

## 1.10.6

- guardrails: `psql` output with several results, or `\echo` and `\pset` lines, no longer
  crashes the [PII guard](../guardrails/pii.md) and loses the output. Each result is masked by
  its own header. (#65)

## 1.10.5

- guardrails: the [secret-file](../guardrails/secret-files.md) and
  [settings-file](../guardrails/settings-files.md) guards cover every Claude config
  directory: the session's `CLAUDE_CONFIG_DIR`, whatever its name, and any directory in home
  whose name starts with `.claude`. Both follow `$CLAUDE_CONFIG_DIR` and a symlinked home or
  `CLAUDE_CONFIG_DIR`, and the settings guard also follows `cd` and `env -C`. The secret
  guard also protects the PII key under `XDG_STATE_HOME`. Before, only `~/.claude` and
  `~/.claude-work` were known by name. (#58)
- guardrails: the [skipped-hooks ask](../guardrails/git.md#skipped-hooks-and-signing-ask) reads
  `GIT_CONFIG_PARAMETERS` the way git does, so the `'core.hooksPath'='/dev/null'` form that
  git 2.31 and later writes asks too, and a value that only mentions `core.hooksPath` no
  longer asks. (#58)
- guardrails: two sessions that find a dead install lock no longer both take it over and both
  download. (#59)
- guardrails: when the data directory cannot be written, a guard's BLOCKED message says the
  binary cannot be installed, instead of "Installing it in the background now" or "The last
  install failed". (#62)
- memory: `memory version` prints the release and commit, and the MCP server reports the
  release version instead of `0.1.0`. A data directory it cannot write is logged as `cannot
  write <data>/bin; memory is off this session` instead of failing silently. (#62)
- memory: the handoff skill names the plugin's work-state tool,
  `mcp__plugin_memory_memory__work_state_write`, and the SessionStart context no longer says
  local files are copied into `deliverables/`. (#60)
- Docs: the fixes from a full docs audit, including the privacy page, the hooks reference,
  observe mode and the release process. (#60)

## 1.10.4

- memory: two sessions that install the binary at the same time download it once, also
  where `mkdir` is uutils (Ubuntu 25.10 and later). (#57)

## 1.10.3

- guardrails: two sessions that install the binary at the same time download it once, also
  where `mkdir` is uutils (Ubuntu 25.10 and later). (#56)

## 1.10.2

- guardrails: an install into a data directory that cannot be written says "cannot write"
  instead of "another install is running". (#55)
- guardrails: `team-init` names the settings file under `CLAUDE_CONFIG_DIR`. (#55)

## 1.10.1

- guardrails: an install with no `curl` on `PATH` says "curl not found" instead of a failed
  download. (#54)
- Docs: how to [run guardrails from a terminal](../guardrails/index.md#run-it-from-a-terminal), and the install
  failure reasons in [Troubleshooting](troubleshooting.md). (#54)

## 1.10.0

- guardrails: the [status line](../guardrails/statusline.md#the-rc-segment) shows `⇄ rc` while
  Remote Control is connected. (#52)
- memory: one daemon reads the transcripts of every Claude config directory into one
  database, whichever account started it. (#53)

## 1.9.0

- guardrails: [`/guardrails:setup`](../guardrails/setup.md) walks you through a first
  configuration, and `team-init` prints settings for a
  [team rollout](team.md). (#49)
- guardrails: doctor warns when the broodhall plugins are at different versions or behind the
  marketplace ([Version skew](team.md#version-skew)). (#49)

## 1.8.0

- memory: saves each compaction summary, so search finds it, through a new `PostCompact` hook
  ([Hooks](../reference/hooks.md#memory)). (#48)

## 1.7.1

- guardrails: after an update, the guards run the previous version's binary until the new
  one downloads, instead of blocking. (#50)
- memory: after an update, the MCP server serves from the previous version's binary, or
  waits for the download, so its tools are not lost for the session
  ([Updating](updating.md#between-the-update-and-the-download)). (#50)

## 1.7.0

- guardrails: config files, state files and environment variables move to the `guardrails`
  name. The `claude-tools` names keep working ([Older names](../guardrails/options.md#older-names)). (#51)
- Release: publishing the draft release retries, and a draft is never deleted once its tag
  is on `main`. (#47)

## 1.6.0

- guardrails: the binary is renamed from `claude-tools` to `guardrails`, along with its
  release assets. (#45)

## 1.5.3

- rtk: installs over HTTPS, so no GitHub SSH key is needed. (#44)

## 1.5.2

1.5.2 has no GitHub release: its draft was deleted after the tag was pushed, so its binaries
cannot be downloaded. Update to 1.5.3 or later. 1.7.0 keeps this from happening again.

- memory: `run.sh cost` finds the plugin data directory when run from a terminal. (#40)
- guardrails: `write-handoff` keeps background jobs that differ only in digits apart, and
  keeps the count of jobs it left out. (#42)

## 1.5.1

- memory: `memory cost` prices `claude-opus-4-0`, and a price entry no longer matches a model
  name that continues with more digits. (#37)

## 1.5.0

- memory: records the token counts of every response and adds `memory cost`, a report of
  cost per day and session and of large cache writes
  ([Token cost](../memory/index.md#token-cost-and-cache-misses)). (#36)

## 1.4.0

- guardrails: the sweep guard asks before git sweeps up another live session's files
  ([Shared checkout](../guardrails/shared-tree.md)). (#34)
- memory: marks notes whose files changed since they were written
  ([Stale notes](../memory/index.md#stale-notes)). (#35)

## 1.3.0

- guardrails: `guard-report` shows whether asks ran after they were asked. (#33)

## 1.2.0

- guardrails: [observe mode](../guardrails/options.md#observe) and `guard-report`. (#31)
- guardrails: closes shell wrapper gaps, and asks on git hook bypass and on download-and-run
  ([Download and run](../guardrails/download-exec.md)). (#32)
- guardrails: read-dedup forgets its ledger when the session compacts. (#30)
- context-guard: declares guardrails as a plugin dependency, so installing it installs
  guardrails. (#29)

## 1.1.0

- memory: a redesigned local web viewer ([UI and Quack](../memory/ui-and-quack.md)). (#28)

## 1.0.1

- The marketplace adds the [rtk](../rtk/index.md) plugin, from the jj-scoll/rtk fork. (#24)
- Release: only commit titles and the breaking-change footer decide the version bump. (#25)

## 1.0.0

- Releases are automatic, and guardrails, memory and context-guard share one version. memory
  downloads from the same `vX.Y.Z` release as guardrails, and the `memory-v` tags end. (#23)

This was not a breaking change. The release script of the time read `#major` in the prose of
a commit body as a major bump; 1.0.1 fixed that. Nothing changed in the plugins' options or
behaviour between 0.3.3 and 1.0.0.

## Before 1.0.0

- **0.3.0 to 0.3.3:** guardrails gains the opt-in rtk rewrite, config-gate, the receipt, the
  handoff gate and compact-guard, write-handoff and autoclear, the status line and doctor.
  All guards are on by default and fail closed. context-guard 0.1.0 arrives. The patch
  releases fix checksum handling and the status line's handoff segment.
- **memory 0.1.0:** the first memory release, under its own `memory-v0.1.0` tag.
- **0.2.0:** the marketplace is renamed `broodhall` and the docs site starts.
- **0.1.0 to 0.1.2:** guardrails as a plugin, from the earlier `jj-scoll` marketplace.
