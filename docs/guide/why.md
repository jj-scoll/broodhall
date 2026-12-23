---
title: "Why use broodhall with Claude Code"
description: "What the broodhall plugins add to Claude Code permission rules, auto mode and the sandbox, and what they do not do."
---

# Why

Claude Code already has permission rules. You can allow `Bash` and still stop some commands: a
deny rule such as `Bash(git push --force *)` blocks what it matches, in every permission mode. If
a few rules like that cover what worries you, you do not need this plugin.

Rules have two limits that matter here. They match the command as Claude usually writes it, so
the same action spelled another way can pass. The Claude Code documentation says that such a rule
"isn't a security boundary around the program", and names a hook as the way to inspect the full
command text ([what a Bash rule doesn't match](https://code.claude.com/docs/en/permissions)).
And a rule can only allow, ask or deny: it cannot let a command run and hide the secret in its
output.

guardrails is that hook, already written. It reads each tool call before it runs, resolves the
common ways to spell a dangerous command, and answers in one of four ways.
[How it compares](compare.md) sets it beside Claude Code's own protections and other plugins.

!!! why "Why it exists"
    The commands that cost the most when they go wrong, such as a recursive delete of a home
    directory or a force-push, are a tiny fraction of what Bash is used for. A refusal or a prompt
    on only those commands costs less than approving everything or approving nothing, and nobody
    should have to write and test the list from scratch.

## What it says back

Each reply below is the exact text the guard binary returned for that command, captured from
a binary built from the exported source, with every guard family on (the plugin default).

### BLOCK

The call does not run. The hook exits with status 2 and its message goes back to Claude.

```text
BLOCKED: 'rm -rf ~' is a high-risk destructive operation. Confirm with the user before attempting this.
```

`git push --force origin main` gets the same kind of reply. `git push --force-with-lease`
passes.

### ASK

The call waits for you. Claude Code shows the reason and you approve or refuse. This is the
reply to `git reset --hard`:

```text
ASK: git reset --hard discards uncommitted changes and moves the branch. Confirm with the user before running it; prefer a reversible step (git stash push, a backup branch, git status first).
```

### MASK

The call runs, but its output is rewritten so secret values do not reach the model. A Bash
read of a file in the protected set, here `~/.aws/credentials`, is rewritten to run through
the guardrails binary. This is what Claude sees for a credentials file holding example keys:

```text
[default]
aws_access_key_id = [aws-access-key:39581a]
aws_secret_access_key = [aws-secret-key:e9c9f3]
```

The values stay in the file. Equal values share a tag, so Claude can still tell that two
settings match.

### NOTE

The call runs, and a short note rides along for Claude. Nothing is blocked. This is the note
for `docker build -t x .`:

```text
SLOW_OP: `docker build` detected. Only run this if there is a concrete reason (e.g. verifying an image). If this is exploratory, use a cheaper check first.
```

## Design choices

- **Fails closed once installed.** The hooks that gate tool calls are configured with
  `onFailure: block`. If the guard binary fails while checking a call, Claude Code blocks
  that call rather than letting it through unchecked.
- **Blocks on a missing binary, unless you opt out.** If the binary was never downloaded,
  the launcher exits 2 with a message that says what failed, how to retry and how to opt
  out, so no call runs unchecked. Turn on the `fail_open` option to let calls through
  unguarded instead. A failed download never stops the session start itself.
- **One static binary.** The hooks are a single Go program with no runtime dependencies. It
  is downloaded once per plugin version and installed only when its sha256 is the one the
  release committed to the git repository beside the launcher. That stops an archive swapped
  in the GitHub release; it does not protect against a change to the repository itself. See
  [How a download is checked](install.md#how-a-download-is-checked).
- **Nothing leaves the machine from the guards.** The binary's dependency graph contains no
  networking packages, so the guards make no network calls of their own. The only thing in
  the plugin that touches the network is the launcher script, which fetches the release
  tarball (and, for a version whose plugin directory has no `checksums.txt`, the release's
  copy of it) from this project's GitHub releases at session start, when the binary for that
  plugin version is not already on disk. The guards run `git` locally,
  to read your `user.email` and to look for unpushed commits. When a read is masked, the
  guard runs the command Claude asked for, so that command does whatever it would have done
  anyway.

## What it isn't

guardrails is not a sandbox. It reads the command text and tool arguments Claude Code hands
it and applies rules; it does not contain a process, and a command written to dodge the
rules can get past them. It is aimed at accidents and at a model that does not know a
command is dangerous, not at someone set on defeating it. You can turn guard families off in
the plugin options or disable the plugin altogether, and nothing stops you running the same
command yourself in a terminal.
