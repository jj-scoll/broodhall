# Secret files

<span class="badge badge-mask">MASK</span> a Bash read of a credentials file.
<span class="badge badge-block">BLOCK</span> the Read tool on one.
<span class="badge badge-ask">ASK</span> for any other use of one, and for Edit and Write.

!!! why "Why it exists"
    Everything Claude reads goes into the conversation, and from there into the transcript.
    A cloud credentials file or an SSH key read in plain text is a secret now sitting in
    places you do not control. Claude rarely needs the value itself, only the structure of
    the file or the tool that uses it. So a read shows the file with the values masked, and
    anything the mask cannot cover is put to you instead.

## Which path asks, and which masks

The same file gets a different answer depending on how Claude reaches it.

| How | Answer |
| --- | --- |
| Bash, a plain reader: `cat`, `head`, `tail`, `grep`, `rg`, `sed -n 'Np'`, `jq .`, `yq .` | **MASK.** The call runs, rewritten to go through `guardrails redact --secrets`. |
| Bash, anything else that names the file: `base64`, `cp`, `python`, a redirect, `find -exec` | **ASK.** |
| The Read tool | **BLOCK**, with a pointer to `cat` in Bash, which is masked. |
| Edit, Write, MultiEdit, NotebookEdit | **ASK.** |
| Bash, a command that holds a secret-shaped value (a token, a key) | **ASK.** |

So the plugin does not ask before a plain read of a secret file. It masks the Bash read and
refuses the Read tool. It asks before the routes the mask cannot cover, and before writes.

## What it protects

These files, plus the ones you add:

`~/.aws/credentials`, `~/.aws/sso/cache/*.json`, `~/.aws/cli/cache/*.json`,
`~/.ssh/id_rsa`, `id_ecdsa`, `id_ed25519` (and the `_sk` variants), `~/.netrc`, `~/.pgpass`,
`~/.docker/config.json`, `~/.config/gh/hosts.yml`, `~/.config/mark.toml`, `~/.kube/config`,
`~/.pypirc`, `~/.git-credentials`, `~/.config/gcloud/application_default_credentials.json`,
`~/.config/gcloud/credentials.db`, `.credentials.json` and `.claude.json` in every Claude
config directory, `~/.claude.json`, and
the PII key. These files are protected by name, in any directory (a project `.env` as much
as one in your home): `.env`, `.env.*`, `.npmrc`, `.pypirc`, `.git-credentials`, `*.tfvars`,
`*.pem` and `.mcp.json`. The templates `.env.example`, `.env.sample` and `.env.template` are not
protected, and neither is `*.tfvars.example`.

- A Claude config directory is the session's `CLAUDE_CONFIG_DIR`, whatever its name, or a
  directory right in your home whose name starts with `.claude`: `~/.claude`,
  `~/.claude-work`, `~/.claude-personal`. It counts even before it exists, and a command
  may name it as `$CLAUDE_CONFIG_DIR`. A config directory with another name that this
  session does not use is not covered. Add it to `secret-paths`.
- The PII key is `~/.local/state/guardrails/pii-key`, or under `$XDG_STATE_HOME/guardrails/`
  when `XDG_STATE_HOME` is set. That is where the plugin keeps it.
- `~/.config/mark.toml` is the config of [mark](https://github.com/kovetskiy/mark), a
  Markdown-to-Confluence tool. It holds an Atlassian API token in plain text.

`.claude.json` and `.mcp.json` hold the `env` and `headers` of MCP servers. Projects commit
`.mcp.json`, mostly with nothing secret in it, so it passes unguarded only when it parses as
JSON and every value in it is plainly harmless: a `${VAR}` reference, a command, flag, path,
package name, or URL without a query or password, and nothing but a reference under a
secret-looking name. Anything else counts as a credential, including a file with comments and
a long random-looking part of a path (a Nix store path does it). It is then read through the
mask like any secret file. `find -name .mcp.json` and `claude --mcp-config .mcp.json` only
name it and pass; a `find` whose output is substituted, saved, or piped into more than a
line filter such as `head` or `wc` counts as a read of it. A short opaque value under a name
that says nothing (`"THING": "hunter2"`) is not seen.

The mask hides token shapes, values under secret-looking keys (`X-API-Key`, `SLACK_BOT`,
`--api-key=...`), `Authorization` and `Cookie` credentials, and the argument after a flag such as
`--token`. It leaves `command`, `args` and the rest readable, so a broken server entry
can still be repaired. Masked is not always hidden: the mask does **not** hide a token of no known shape in a
URL path, or in the argument after a flag that says little, such as `--key` or `-t`. A hit on
`?api_key=` or `--api-key=` can hide the rest of its line. `git add`, `status`, `rm`, `mv`,
`check-ignore` and `ls-files` on `.mcp.json` print none of it and pass.
`git show REV:path` and `git cat-file -p REV:path` are read as reads of the path, and ask.

Add a path or glob per line to `~/.config/guardrails/secret-paths` (`~` allowed, `#`
comments). With `XDG_CONFIG_HOME` set, the file is
`$XDG_CONFIG_HOME/guardrails/secret-paths`. That list adds to the defaults, and the list
file is protected too. See [Options](options.md).

## What it does

### Masked reads

For `cat ~/.aws/credentials`, the guard lets the call run but replaces the command:

```text
guardrails redact --secrets -- cat ~/.aws/credentials
```

and tells Claude why, in a note that rides along:

```text
pre-tool-use masked this read of a protected secret file (`guardrails redact --secrets`): token shapes show as [kind:tag] and values under secret-looking keys as [secret:tag]; equal values share a tag. The real values stay in the file: run the tool that uses it rather than copying values.
```

For a file holding AWS's documentation example keys, Claude sees:

```text
[default]
aws_access_key_id = [aws-access-key:6fa5b0]
aws_secret_access_key = [aws-secret-key:07646e]
```

The tags are derived per machine, so yours differ. Only flags that print whole lines keep
the mask working (the key name must stay on the line); other flags on a reader ask instead.
A recursive `grep`, `rg` or `git grep` of a directory that holds a protected file is masked the
same way. For a directory that holds a protected path from the list above (such as `~/.aws`)
every line is masked. For one that only holds a file protected by name (`.env`, `*.tfvars`,
`*.pem`), the search runs under `redact --secrets --by-file`, which masks the lines whose
file name is protected and leaves the other hits as they are. The password of
`scheme://user:pass@host` is masked as `[url-password:tag]` wherever the mask runs; the
scheme, user and host stay readable.

In auto mode a rewrite can be denied, and Claude then re-issues the rewritten command as
it is. The guard lets that through, without wrapping it again, when it is exactly its own
wrapper: this plugin's binary, `redact --secrets --`, then a reader the mask accepts. A
wrapper with another binary (even one named `guardrails`), another flag, or a reader flag
that would ask, is judged as if the wrapper were not there, and so is one behind `sudo` or
`env`. Each pipeline stage and each `&&` part is judged on its own, so a later `cat` of the
same file that is not wrapped is masked, or asks.

### Asks

```text
ASK: it reads or writes a protected secret file in a way the mask cannot cover. Plain cat, head, tail, grep, rg, sed -n 'Np' and jq . reads are masked; ls, stat, test and wc pass; a value the command only passes to the tool that uses it can be captured, T=$(sed -n 's/^password = "\(.*\)"$/\1/p' FILE), but only the user can approve showing or copying it. Confirm with the user before running it.
```

That is the reply to `base64 ~/.aws/credentials`, `cp ~/.aws/credentials /tmp/c`,
`echo hi > ~/.aws/credentials` and `bash -c 'cat ~/.aws/credentials'`. A protected path
spelled out anywhere else in the command text asks too (not the by-name files such as
`.env`, which ask only when named as an argument or redirect target). Edit and Write on a protected file ask:

```text
ASK: /home/you/.aws/credentials is a protected secret file. Confirm with the user before running it.
```

A command that carries a secret-shaped value, such as a GitHub token in a header, asks:

```text
ASK: the command holds a secret-shaped value (GitHub token ghp_..6789). Prefer a file or variable the tool reads itself. Confirm with the user before running it.
```

### Read: blocked

```text
BLOCKED: /home/you/.aws/credentials is a protected secret file. Read it in Bash with `cat /home/you/.aws/credentials`: pre-tool-use masks its values.
```

The block runs in the plugin's Read hook (`large-read-guard`), not in `pre-tool-use`. See
[Read limits](read-limits.md).

## What passes

- The same commands typed behind `rtk`, `rtk proxy`, `rtk bypass` or `timeout N`: the guard judges
  the command that runs. `rtk grep KEY FILE` on a protected file is masked and runs as plain
  `grep`. rtk's own `read`, `test`, `err`, `summary` and `run` still ask.
- `git grep`, also as `git -C DIR grep`, with a protected name such as `'*.tfvars'` among its
  paths: it runs, masked.
- `ssh`, `scp` and `sftp` given a key to log in with: `-i ~/.ssh/id_ed25519` or
  `-o IdentityFile=...`. Copying the key, or naming it in the remote command, still asks.
- A secret-shaped value in the text of `cat > FILE <<'EOF'`, which does what the Write tool does.
- `ls -l`, `stat`, `test`, `wc -l` and the other metadata commands on a protected file.
- `grep` or `rg` with `-l`, `-c` or `-q` (or `--files`), which print file names or counts and
  no lines.
- Output captured into a variable and not shown, such as
  `T=$(sed -n 's/^aws_secret_access_key = \(.*\)$/\1/p' ~/.aws/credentials)`. Masking
  would break the value the command goes on to use. The variable may feed a consumer
  (`PGPASSWORD=$T psql ...`, `curl -H "Authorization: $T" ...`). A command that then
  echoes, prints, `tee`s or `cat`s it, or redirects it to a file, asks with
  `secret-file:capture`.
- Reading any file that is not protected.

This is a speed bump, not a wall. Claude runs as you, and a script written earlier or a path
built from variables gets past the check. So does a program that opens the file itself:
`cat .env` is masked, but `python3 -c "print(open('.env').read())"` is not seen, because
a file name alone in a script is not a reason to ask. A recursive `grep`, `rg` or `git grep` is
masked for a directory that holds a protected file.

A search that reads only what it names is not such a search. `rg` or `grep -r` given only
regular files reads those files, and `rg` with no path that is fed by a pipe, a heredoc or an
input redirect reads that. Plain `rg` also skips hidden files, so a tree whose only protected
files are hidden ones (a `.env`) is left alone, unless the call can open them: `--hidden`,
`-uu`, any `-g` or `-t`, a `!` line in an ignore file that names the file, or a
`RIPGREP_CONFIG_PATH` file that sets one of these.

Both rules apply only when every word of the call is known as written. A variable, a command
substitution, a brace, a dotted glob, a `cd` to an unknown place, or a command that also
sources a file, evaluates text, defines an alias or a function, or sets `dotglob`, counts as a
search of the whole tree, hidden files included; so does a flag the guard does not know. (A
quoted `"$x"` right after `-e` is a pattern and is allowed.) Not seen: an `rg` alias,
`dotglob` or a `RIPGREP_CONFIG_PATH` that only your shell profile sets, `!` lines in your
global gitignore, and a search run from inside a listed directory such as `~/.aws` without
naming it.

The `.env` kind is found by a walk of the directory, skipping `.git`, `node_modules`,
`vendor`, `.direnv`, `.terraform` and `.venv`. A tree of more than 20000 entries or 5000
directories counts as holding one, so the search is masked and loses rtk's compression, and a
`.env` inside a skipped directory is not masked by name. A 10 second limit, shared by all
walks of one command, covers a filesystem that stalls, and is the longest the walk can take. Its lines are
recognised by the file name at the front of each output line, so `grep -h`,
`rg --no-filename`, `--heading` and `-Z` searches (no name to read) and files protected only
by a line of your `secret-paths` list are not masked that way; name the file.

## Turning it off

You cannot. This guard has no family name in `disabled_guards`: with `pii`,
`raw-client-data`, `session-url`, `egress`, `git` and `sweep` all off, a Bash read of
`~/.aws/credentials` is still masked and the Read tool still blocked. You can approve each
ask when it appears, or disable the plugin. See [Options](options.md).
