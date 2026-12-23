---
description: "What the memory plugin stores, what it sends to Anthropic to write notes, and what it masks or never keeps."
---

# Privacy and redaction

## Do transcripts leave the machine?

Yes, in one place. To write each note, the daemon runs `claude -p` as a child process, with
`--model claude-haiku-5-5`, and passes the tool call on its standard input. That is the same
`claude` command you use, on your `PATH`, signed in as you. The request goes to Anthropic
like any other Claude request, and the usage counts against your account. With several accounts
on one machine, every note is written through the account that started the daemon, so tool calls
from one account can go through another; [Several accounts](options.md#several-accounts) shows how
to fix which one.

The same command writes the session summaries, and for those it sends your prompts and the
titles of the session's notes (see [What is sent](#what-is-sent)).

`memory import` (see [Import past sessions](index.md#import-past-sessions)) is local. It reads
old transcripts into the database, sends nothing, and never starts `claude`. The history it
adds is not queued for notes and gets no summary. If you later continue an old session, the
summary written for it can include that session's imported prompts, as for any session.

Nothing else is sent anywhere. The daemon's own code makes no outbound network request. The
database, the UI and the Quack server stay on your machine (see
[UI and Quack](ui-and-quack.md)). The only other download is the program itself, from this
repository's GitHub release, described in [Install](../guide/install.md).

The child process is started with no tools, no MCP servers, no slash commands, no settings
sources and no saved session. It runs in its own directory, `observer-cwd`, under the state
directory, and with `MEMORY_OBSERVER=1` in its environment so it can be recognised.

## What is sent

For each queued tool call:

- the tool name,
- the tool input, and
- the tool output.

Each of the three is masked first (below), then cut to its first 6,000 and last 2,000
characters if it is longer. The cut happens after masking, so it cannot expose half of a
secret.

For each session summary:

- your last 30 prompts in that session, each cut to its first 1,500 and last 500 characters
  if it is longer, and
- the titles of the session's last 100 notes, each cut to 200 characters.

Both are masked first, then cut. Nothing else from the session goes into a summary request.

Compaction summaries are not sent anywhere. The `memory` program masks them before it writes
them to the `compactions/` folder in the state directory, and the daemon masks them again
before they are stored. Only masked text reaches the database or Claude.

Some files can hold the summary unmasked. The same text is already in your Claude Code
transcript. The first three are in the `compactions/` folder and are mode 0600:

- `compactions/raw-*.json`: the hook launcher saves the raw payload when the `memory` program
  is not installed yet, fails, or is stopped for taking too long. The daemon masks it when it
  reads it and then deletes the file. The file stays while the daemon is not running, or if
  the database returns an error.
- `compactions/rejected/`: a file the daemon cannot use (for example a session id with odd
  characters) is moved here as it is, so it can still hold unmasked text. Nothing in this
  folder is ever stored or shown. The daemon deletes entries older than 7 days.
- `compactions/.*.tmp`: a half-written file left by a hook that was stopped. The daemon
  deletes these after 1 hour, while it is running.
- `memory-hook.*/in` in your temporary directory: the launcher copies the payload of every
  hook there (the folder is mode 0700) and removes it when the hook ends. If the hook is
  killed hard, the copy stays until the system cleans the temporary directory.

Tools in the skip list are never sent. By default these are `listmcpresourcestool`,
`slashcommand`, `skill`, `todowrite` and `askuserquestion`. You can change the list, and add
a pattern that skips matching Bash commands, in [Options](options.md).

## What is masked

Redaction runs when a transcript line is read, before anything is stored, and again before
the payload is built. It replaces secret-shaped strings, such as API keys and tokens, the
password in a URL (`postgres://user:password@host`), and the value after a secret-looking
key, such as `password=...` or `token: ...`, with a tag. The same input always gets the same
tag. A value that follows `--password=` or a query parameter is masked past `&` and quotes,
unless a closing quote or JSON shows where it ends, so more than the secret can be masked. An
unquoted value ends at the first space. Text inside JSON, such as the content of a written file
or JSON held as text (`\"password\": \"...\"`), is masked by the same rules as plain text.

Some rules are narrower:

- The credential of an `Authorization` or `X-Api-Key` header is masked, keeping the scheme
  word, when it is a whole quoted string after a scheme word, or has 8 or more characters with
  a digit. An `Authorization` credential that ends in `:` is not masked.
- `--token value` on a command line and `Cookie` values need 8 or more characters with both
  letters and digits.
- `..._PAT` and `..._BOT` variables need 16 or more characters with both letters and digits.
- Text inside JSON is read up to eight levels of JSON inside JSON. JSON's escapes are undone, and
  of those of shells and programming languages `\'`, `\xHH` and a single quote inside a
  single-quoted shell word (`'\''`). A value behind any other escape can stay readable.
- In source code, the value in `x["NAME"] = "value"`, `setenv("NAME", "value")` and
  `getenv("NAME", "default")` is masked when the name ends in a word for a credential, such as
  `_PASSWORD`, `_TOKEN`, `_SECRET` or `_API_KEY`, and the value is not a path or a variable.
- A value that starts with `{` can stay readable, in plain text too.
- A flag ending in `-version` or `-limit` is left alone only when its value is a plain number
  or version.

The masker is the one [guardrails](../guardrails/secret-files.md) uses, with the same rules,
including those taken from gitleaks. Rows stored by an earlier version were masked with fewer
rules and are not masked again: an upgrade does not rewrite what is already in the database.

User prompts, Claude's replies, tool inputs, tool outputs and text saved by `save_memory` or
`work_state_write` all pass through it. Calls described in [What is never kept](#what-is-never-kept) lose their
content first, then what is left is masked.

`work_state_write` takes keys and values apart, so it masks them together: under a
secret-looking key the whole value is one tag, numbers included. Under `auth`, `api`, `key`
or `token`, a value of three words or more is read as text and masked like any other. Key
and list names are masked too when they hold a secret pattern, or a `key=value` whose value
looks like a secret. Names such as `api:v2` or `sort_key` stay as written. A short ordinary value under such a
key (`{"auth": "done"}`) is masked as well.

## What is never kept

Some tool calls are kept without their content, whatever it looks like. This runs before
anything is stored, so the stored row and the text sent to Claude are the same.

- **Credential files.** A tool call that reads a credential file is kept without its
  output. This covers `Read` and `Grep` on the file, and a `Bash` or `PowerShell` command
  that names it. A call that writes one (`Write`, `Edit`, `MultiEdit`, `NotebookEdit`) is
  kept with the path only, not what it wrote. The list is the one the
  [guardrails secret-file guard](../guardrails/secret-files.md) uses: `.env` and `.env.*`
  (not `.env.example`, `.env.sample` or `.env.template`), `*.tfvars`, `*.pem`, `.npmrc`,
  `~/.ssh/id_*` (not the `.pub` files), `~/.aws/credentials`, `~/.kube/config`,
  `~/.netrc`, `~/.docker/config.json` and the rest of that page's list. Lines you add to
  guardrails' `secret-paths` file are not read here.
- **Credential commands.** A Bash command whose output is a credential is kept without its
  output. The list is short and fixed: `gh auth token`, `kubectl get secret`,
  `aws configure get *secret*` and `*session_token`, `aws sts get-session-token`,
  `aws sts assume-role`, `aws secretsmanager get-secret-value`,
  `aws ssm get-parameter --with-decryption`, `aws ecr get-login-password`,
  `gcloud auth print-access-token` and `print-identity-token`,
  `az account get-access-token`, `op read`, `vault read`, `vault kv get` and
  `security find-generic-password -w`.
- **Excluded directories.** A session that runs in a directory listed in
  `capture_exclude_dirs` (or in a directory under it) stores nothing from that point on. See
  [Directory levels](#directory-levels).
- **Names-only directories.** A tool call made in a directory listed in
  `capture_names_only_dirs` keeps only the tool name, and whether it errored. Prompts,
  replies and summaries are still kept, masked as usual.
- **`capture_tools` off.** Every call in every session keeps only the tool name and
  whether it errored. Prompts are still kept.

Where the output is dropped, the stored output is `[output not kept: credential file]` or
`[output not kept: credential command]`, and the call is still sent for a note, with that
text in place of the output. A call kept by name only has an empty input, and its output is
empty, or `[error]` if the tool failed. It is not sent for a note, because there is nothing
to write about.

The check reads the text of the command. It finds a file named in the command, also through
`~`, `$HOME`, a quoted word, a pipe, `bash -c`, a `NAME=.env` assignment and a glob such as
`.env*`. It cannot find a path built at run time from a variable the command does not set,
or the file read by a program you wrote earlier. It errs towards dropping: a command that
only mentions `.env` in a commit message loses its output too.

## Directory levels

| Level | How to set it | Stored | Sent to the model |
| --- | --- | --- | --- |
| full | do not list the directory | everything above, masked | as in [What is sent](#what-is-sent) |
| names | `capture_names_only_dirs` | prompts, replies and summaries, masked; tool names and error flags | prompts, for the session summary |
| off | `capture_exclude_dirs` | nothing | nothing |

A directory in both lists is off. Each setting covers the directories under it, matches with
symlinks followed, and ignores a trailing slash. `~/clients` does not cover `~/clients-old`.

Off covers live capture, `memory import`, subagents, compaction summaries, token usage, and
`save_memory` and `work_state_write` (handoffs included) from a project in such a directory,
which are refused.

A session that changes directory into an excluded one stores nothing from then on, also after
it leaves again. What it stored before stays.

What off does not do:

- It goes by the directory the session runs in, not by the files it touches. A session
  elsewhere that reads a file under `~/clients` is captured as usual.
- `save_memory` and `work_state_write` are checked by the project directory alone. A session
  started elsewhere that later moves into an excluded directory can still call them.
- It removes nothing that is already stored. Earlier rows can still show at session start and
  in search. Tool calls and summaries still waiting to be processed are dropped. That also
  covers work queued in an allowed directory when the same session later moves into an
  excluded one. A subagent that ran in an excluded directory takes only its own work with it. If a
  transcript of the session or of its subagents has been deleted, a waiting tool call that the
  session's remaining transcripts do not hold is dropped too.
- It is applied when a transcript is read. If you remove a directory from the list,
  `memory import` can store its past sessions from the transcripts.
- If the `memory` program is not installed yet or fails, the hook launcher still saves a
  compaction summary to `compactions/` (see [What is sent](#what-is-sent)). The daemon
  deletes it without storing it.
- The database still records each transcript file's path and how far it has been read.

Before this version, `capture_exclude_dirs` did what `capture_names_only_dirs` does now. To
keep the old behaviour, move your directories to the new setting.

## What redaction does not do

It matches patterns. It is not a data-loss filter.

- A token that is part of a URL path (`https://host/hooks/<token>`) is not found, unless it
  has a shape of its own: it looks like any other path.
- It does not find personal data such as names, addresses or customer records. For those,
  see the PII guard in [guardrails](../guardrails/pii.md), which is a separate plugin.
- An unquoted value after a secret key is masked up to the first space. A passphrase of
  several words has its first word masked and the rest left readable, unless a secret
  pattern catches it.
- A number after a plural count word such as `tokens` or `keys` (`input_tokens: 1994`) is
  kept, because these are almost always counts.
- Code, file paths and prose are not touched. If a file you read holds something sensitive
  but not secret-shaped, it can be stored and sent.

## How to send less

- Skip a tool or a Bash pattern with the settings file ([Options](options.md)).
- Store nothing for a directory with `capture_exclude_dirs`.
- Keep only tool names for a directory with `capture_names_only_dirs`, or for everything with
  `capture_tools` (see [Options](options.md)).
- Disable or uninstall the plugin ([Uninstall](../guide/uninstall.md)). The daemon stops
  about ten minutes later (see [Turning it off](#turning-it-off)). With the daemon stopped,
  nothing is read and nothing is sent.
- Delete the state directory to remove what is already stored.

## Turning it off

The daemon reads Claude Code's settings and stops when they say the plugin is off: the
account that installed it has `enabledPlugins["memory@..."]` set to `false`, or no longer
lists the plugin, no hook has called for ten minutes, and nothing else enables it (another
`~/.claude*` account, the project settings of a session from the last week, or managed
settings). When any of these settings files is there and cannot be read or parsed it keeps running, because a wrong stop would
lose recording. The reason is written to `memory.log`. A daemon run from a local build never
stops this way. To stop at once, run `pkill -f 'memory serve'`.

Turning the plugin on again starts the daemon with the next session. It then reads on in the
transcripts it was already following, including lines written while it was off; use
[forget](#forgetting) for anything that should not be there.

## Forgetting

`forget` removes recorded text. `memory` is not on your `PATH`, so run it through the
plugin's launcher, in a terminal outside Claude Code:

```sh
m=$(ls -d ~/.claude/plugins/cache/broodhall/memory/*/ | sort -V | tail -1)
sh "${m}scripts/run.sh" forget --session 8f3a21c4          # one session, by id or unique prefix
sh "${m}scripts/run.sh" forget --project github.com/me/app # one project
sh "${m}scripts/run.sh" forget --match 'the text'          # every record holding this text, any case
```

It only shows what it would remove, with an estimate of the disk and time it needs. Add
`--yes` to remove it. `--yes` removes only what a preview has shown: if there is more by
then, it prints the new list and removes nothing until you run it again.

- `--session` takes the session, its forks and the forks of those.
- `--project` takes the rows of that one project, and names the project it resolved to. A
  name that fits several projects lists them and removes nothing. In a session that also
  wrote for another project, or wrote a fact for every project, only this project's rows go.
- `--match` reads prompts, replies, tool input and output, notes, summaries and to-do values,
  and removes the rows that hold the text. Where it was recorded (branch, directory, file
  path, model, project name) is not searched for removal: matches there are reported and
  stay.

Before it stops the daemon it checks that the search extension loads, that the files are
writable and that the disk has room. It then copies the database, deletes from the copy,
writes what is left into a second new file, checks every table's row count and the text,
and only then renames it over the old one. If anything fails, including a full disk, the old
database is left as it was. It also rewrites the daemon log, removes waiting compaction
captures and half-written backups that hold the text, and rewrites every kept
[backup](index.md#backups) without it. A backup that cannot be read is left as it is and
named in a warning. The daemon is not restarted from your terminal, which lacks the settings
Claude Code gives it; the next Claude Code session you start runs it again.

A preview stands for one hour and for the database it read. If the text stays anywhere the
command can see, the run ends with a line starting `The text is NOT gone:` that names it: a
column saying where something was recorded, the same column in a saved backup, or a file copy
under `deliverables/` in the state directory, which older releases saved and which is yours to
delete. Log lines holding the text are removed. A forget that is killed can leave a full copy
of the database in `forget.tmp` in the state directory until the next forget or the next
daemon start.

It asks for free space of about four times the database's size, plus the largest backup.
Memory is stopped while it runs. Measured on synthetic data on one busy machine, so treat
both as rough:

| Notes | Database | Preview | `--yes` | Extra disk at its peak |
|---|---|---|---|---|
| 10,000 | 21 MB | 1 s | 12 s | 69 MB (3.2 times) |
| 40,000 | 60 MB | 4 s | 41 s | 195 MB (3.3 times) |

A second test with 40,000 observations took 1 min 53 s, most of it rebuilding the search
indexes. The estimate the preview prints leans to the slow side.

What was forgotten is listed by id, without text, so that tailing and import do not read it
in again. A forgotten session stays forgotten even if you continue it.

It does not reach:

- Claude Code's own transcripts under `~/.claude*/projects`, which hold the same text unmasked.
- What was already sent to Claude to write notes.
- Freed disk blocks of the old files, copies of backups you made elsewhere, and filesystem
  snapshots.
- With `--match`: text in a transcript that memory has not read yet, a paraphrase in a note,
  and the columns named above. Use `--session` to remove a whole conversation.
- With `--session` or `--project`, once the database no longer knows the session (after a
  lost database, for example): the backups that still hold it. Use `--match` for those.
- A rollback to an older version of the plugin: it ignores the list of what was forgotten,
  so it can read that text in again from Claude Code's transcripts.

Nothing is ever forgotten or expired automatically.

## Masking stored records again

Masking gets better between releases, but what is already stored keeps the form it was stored
in, and a record from an older release can still hold a readable secret. `remask` masks it
again with today's masker:

```sh
m=$(ls -d ~/.claude/plugins/cache/broodhall/memory/*/ | sort -V | tail -1)
sh "${m}scripts/run.sh" remask        # how many rows of each table would change
sh "${m}scripts/run.sh" remask --yes  # do it
```

Without `--yes` it changes nothing. It masks prompts, replies, tool input and output, notes,
summaries, to-do lists and the reasons logged with them. With `--yes` it stops the daemon,
writes a new database that never held the old text, checks every table's row count and content
against the old one, and renames it over the old one. If anything fails, the database is left
as it was. The next Claude Code session you start runs the daemon again.

**The old text is still on your disk afterwards.** The old database is kept whole in
`backups/memory-before-remask-<UTC time>.duckdb` in the state directory, and the daily
[backups](index.md#backups) (`backups/notes-*.jsonl.gz`) hold notes as they were. Once memory
works as you expect, delete them; the run prints the command:

```sh
rm ~/.local/share/memory/backups/memory-before-remask-*.duckdb ~/.local/share/memory/backups/notes-*.jsonl.gz
```

The daemon writes a new notes backup, from the masked database, within a day. Until you delete
the old database, [forget](#forgetting) says the text is not gone and names the file. To go
back to it, stop the daemon, delete `memory.duckdb.wal` if there is one (it belongs to the new
database) and copy the old database over `memory.duckdb`. `restore` masks what it reads from a
backup, so a backup made earlier does not bring the old text back.

Masking finds known shapes of secrets, not every secret, so a second run may still change a
few rows. Not masked again: where something was recorded (branch, directory, file path), the
daemon log, waiting compaction captures, file copies under `deliverables/`, and Claude Code's own
transcripts. A value in a JSON field that cannot be masked in full without breaking the JSON is
masked as far as it can be, and the run says how many there are; [forget](#forgetting) removes
such a record. A `memory.duckdb` that is a symlink is refused.

It asks for free space of twice the database's size, plus 64 MB; keeping the old database
takes none while it runs. Measured on synthetic data on one 16-thread machine, so treat it as
rough:

| Database | Preview | `--yes` | Extra disk at its peak | Peak memory |
|---|---|---|---|---|
| 36 MB | 3 s | 8 s | 60 MB (1.7 times) | 0.3 GB |
| 241 MB | 26 s | 65 s | 311 MB (1.3 times) | 1.4 GB |

## What is stored

The database holds your prompts, Claude's replies, tool inputs and outputs (all masked, and
left out for the calls in [What is never kept](#what-is-never-kept)), and the notes and
summaries. It is a file in the state directory. A reply is the text Claude
wrote to you, one row per text block. Thinking blocks are not stored. Replies from
subagents and from the observer are not stored. Replies are masked as they are read, like
prompts, and are never sent anywhere: the observer and the summary writer do not see them.
Each session also keeps the git branch and the model last seen in its transcript.

The database also holds a search index over the prompts, replies, tool inputs and the file
paths of file tool calls (see [Raw search](index.md#raw-search)). It is made of the same
masked text, split into words, so it adds no new text. For each file a note names, it also holds a
hash of that file's content at the time (see [Stale notes](index.md#stale-notes)); the hash
is not sent anywhere. Treat it like your transcripts, which it mirrors.
