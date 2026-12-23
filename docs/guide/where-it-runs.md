---
description: "What happens to a guardrails question when nobody can answer it, and which kinds of Claude Code session run the plugins."
---

# Where the plugins run

Most guardrails answers are an [ASK](why.md#ask): the call waits until you approve or refuse
it. That works in a terminal with you in front of it. This page says what happens elsewhere, and
which kinds of session load the plugins at all.

The tables come from the Claude Code documentation as of December 2026. Where they say "not
checked", neither that documentation nor our own tests settle it.

## What an ask does

A block does not depend on any of this. It is refused by the hook itself, in every row below
where the plugin's hooks run.

| Session | What an ask does |
| --- | --- |
| Interactive, `default` or `acceptEdits` mode | Shows you the permission prompt, with the guard's reason. |
| Interactive, `auto` mode | Normally still shows you the prompt. The auto-mode classifier does not decide it. |
| `claude -p`, nobody to answer | The call is refused, and Claude reads the guard's reason. Tested with the git guard on Claude Code 2.1.317 and 2.1.347 to 2.1.356. |
| `claude -p` or the Agent SDK, with a program that answers prompts | The run waits for that program. With `--permission-prompts none` the call is refused instead. |
| `dontAsk` mode | Calls that would prompt are refused. That is the documented rule for the mode; an ask from a hook is not mentioned, and not checked. |
| `claude -p` in `bypassPermissions` mode, nobody to answer | The call is refused, and Claude reads the guard's reason. The documentation does not say so; tested with the git guard on Claude Code 2.1.317 and 2.1.354 to 2.1.356. |
| Interactive, `bypassPermissions` mode | Not checked, so do not rely on asks in this mode. Blocks are separate. |
| Desktop app, local session | Not checked. |
| Cloud session | Not checked. |

For an unattended run, decide beforehand what should happen instead of an ask:

- Pass `--permission-prompts none`, so that nothing waits for an answer nobody will give.
- Add a `permissions.deny` rule for anything that must never run there. Deny rules apply in every
  mode, `bypassPermissions` included.
- Do not use `--bare` if you want the guards. It skips hooks, and Anthropic says it will become the
  default for `claude -p` in a future release.

## Which sessions load the plugins

| Session | Are the plugins there? |
| --- | --- |
| Terminal | Yes. |
| VS Code extension, on the same computer | Yes. It reads the same settings as the terminal. |
| Desktop app, local session | Yes, from the same settings. Not in its WSL sessions, where plugins are not available. |
| Subagents | Yes. Plugin hooks also run for the calls a subagent makes. |
| `claude -p` and the Agent SDK | Yes, if they are installed. Plugins that a repository's settings enable may arrive after the first turn; see [Roll out to a team](team.md#one-repository). |
| `claude --bare` | No. Hooks do not run, not even from a plugin passed with a flag. |
| Cloud session (claude.ai/code) | Not from an install on your computer. Whether the plugins work when added to a cloud session is not checked. |
| Windows | Not supported. See [Platforms](install.md#platforms). |

To see what a `claude -p` run loaded, add `--output-format stream-json --verbose` and read
`plugins` in the `init` event.

## Sources

- [Hooks](https://code.claude.com/docs/en/hooks), for what `"ask"` does and who sees it
- [Permission modes](https://code.claude.com/docs/en/permission-modes)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless), for `-p`,
  `--bare` and `--permission-prompts`
- [Install plugins](https://code.claude.com/docs/en/plugins/install) and
  [Desktop](https://code.claude.com/docs/en/desktop), for which sessions share an install
