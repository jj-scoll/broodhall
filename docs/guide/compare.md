---
description: "How broodhall compares with Claude Code permission rules, auto mode, the sandbox and auto memory, and with other guard and memory plugins."
---

# How it compares

Claude Code has its own protections and its own memory, and other people publish plugins that do
similar jobs. This page says what each one does, so that you can tell whether you need broodhall
at all.

It was checked on 22 December 2026 against the Claude Code documentation and each project's
README. All of them change often. If a line here is wrong or out of date,
[open an issue](https://github.com/jj-scoll/broodhall/issues).

## Claude Code's own protections

Start with these. They are maintained by the people who make Claude Code, and guardrails is meant
to run with them, not instead of them.

| Built in | What it does | What guardrails adds |
| --- | --- | --- |
| [Permission rules](https://code.claude.com/docs/en/permissions) | Allow, ask or deny a tool, or one command pattern such as `Bash(git push --force *)`. Deny rules apply in every permission mode. | A list you do not have to write, which also follows the same command through `bash -c`, `sudo`, `env` and other wrappers. Masking, which a rule cannot do. |
| [Check on critical deletes](https://code.claude.com/docs/en/permission-modes) | `rm` and `rmdir` on the root, your home, the working directory and similar paths prompt or are refused in every mode, whatever your allow rules say. | The same idea for `dd` onto a device, force pushes, recursive `chmod` and `chown`, privileged containers and more. |
| [Auto mode](https://code.claude.com/docs/en/permission-modes) | A classifier model judges each action. By default it stops, among others, `curl \| bash`, force pushes, `git reset --hard`, `terraform destroy` and sending sensitive data out. | Fixed rules that give the same answer each time, in or out of auto mode. In auto mode an ask from guardrails normally still reaches you. |
| [Sandbox](https://code.claude.com/docs/en/sandboxing) | The operating system limits which files and hosts a shell command, and every program it starts, can reach. It can hide credential files and variables. Off until you turn it on with `/sandbox`. | Checks on the Read, Edit, Write, web and MCP tools, which the sandbox does not cover, and on what a command does inside the area it may write to. |

**Where the built-in ones are stronger.** The sandbox acts on the running program. guardrails only
reads the text of the call, so a script that opens a secret file itself gets past guardrails, and
the sandbox can stop it. The classifier can judge a command that nobody wrote a rule for. If you
care most about secrets, turn on the sandbox and look at its
[credential settings](https://code.claude.com/docs/en/sandbox-reference) first. Not checked: how
the guardrails mask behaves on a file that the sandbox also hides.

None of these is a complete barrier, and neither is guardrails. See
[What it isn't](why.md#what-it-isnt).

## Other guard plugins

Two well-known ones do much of what guardrails does. Both cover more agents and more platforms.

| | guardrails | [CC Safety Net](https://github.com/kenryu42/claude-code-safety-net) | [destructive_command_guard](https://github.com/Dicklesworthstone/destructive_command_guard) |
| --- | --- | --- | --- |
| Agents | Claude Code | Claude Code, Codex, Cursor, Gemini CLI, Copilot CLI and others | Claude Code, Codex, Cursor, Gemini CLI, Copilot CLI and others |
| Platforms | Linux, macOS | Linux, macOS, Windows | Linux, macOS, Windows |
| Needs | `curl` and `tar`; one Go binary | Node.js 22 or newer | One Rust binary |
| Answers | Block, ask, mask or note | Block | Block, ask or warn |
| Rules for your own commands | None. You can add secret paths and column names for personal data. | JSON rulebooks, and official ones for Terraform, AWS, gcloud and Azure | More than 50 packs, for databases, Kubernetes, clouds and more |
| Letting one call through | You approve the ask. A block has no override in the session. | Rules can be turned off | A one-time code, or an allowlist entry, that you confirm in your terminal |
| Secret files | Masks the values in what Claude reads; blocks the Read tool; asks before other uses | Blocks access, from the shell and the file tools | An opt-in pack for secret-manager commands, and a rule on writes to credential files |
| Data leaving the machine | Asks about secrets in uploads, web requests and every MCP call, and about outside email addresses and phone numbers in uploads, web requests and MCP writes | Its README says it does not watch network egress | An opt-in preset blocks or warns about uploads, mail and transfers |
| Personal data in SQL output | Masked | Not in its README | Not in its README |
| License | MIT | MIT | The project's own license; read it first |

**Pick one of those instead** if you use Windows or another agent, or if you need your own rules
or ready-made ones for a database or a cloud. **Pick guardrails** if you want Claude to keep
working with files that hold secrets without seeing the values, or if you want the checks on
personal data and session links.

Can you run two at once? For blocks, yes: when several hooks answer, Claude Code takes the
[strictest answer](https://code.claude.com/docs/en/hooks). Masking is less certain. If two hooks
both rewrite a command, only one rewrite is kept, and it could be the one without the mask. Not
checked: guardrails together with either of these plugins.

guardrails publishes a [threat model](../reference/threat-model.md) with an attack test for each
threat and a list of bypasses it does not stop.

## Memory

| | broodhall memory | [Auto memory](https://code.claude.com/docs/en/memory) (built in) | [claude-mem](https://github.com/thedotmack/claude-mem) |
| --- | --- | --- | --- |
| What is kept | A note for each tool call, session summaries, and your prompts and Claude's replies | Short notes Claude decides to write: your corrections, preferences and facts about the project | A note for each piece of tool activity, and session summaries |
| Written by | A separate Claude call for each tool call, on your account | Claude, during the session | A second agent, with Claude or another model provider |
| Sent to a model in the background | Yes: tool calls and prompts, masked first | Its page describes none | Yes |
| Reach | Every project and every `~/.claude*` account, in one database | One repository | Every project, with a filter by project |
| Stored in | A local DuckDB file | Markdown files you can read and edit | A local SQLite file; cloud sync is opt-in |
| Search | Full text, over notes and raw sessions | Claude reads the files | Semantic and full text |
| Secrets | Shapes it knows are masked without being asked | You review the files | You mark text with `<private>` |
| Usage analytics | None | See Claude Code's own [data usage](https://code.claude.com/docs/en/data-usage) page | On by default, with a command to turn them off |
| Platforms | Linux, macOS | Wherever Claude Code runs | Linux, macOS, Windows |

broodhall's memory plugin began as a rebuild of claude-mem and still includes parts adapted from it
(Apache-2.0, Copyright 2026 Alex Newman). The files are listed in
[NOTICE](https://github.com/jj-scoll/broodhall/blob/main/NOTICE) in the repository.

Auto memory is on by default and may be all you need. If you install broodhall memory as well, both
load at the start of a session, so you pay for both in context.
Turn auto memory off with `/memory`, or with `"autoMemoryEnabled": false` in your settings, if you
want only one.

broodhall memory is for looking things up later: what was tried, in which session, and what the
command printed. Read [what it sends](../memory/privacy.md) before you install it. There is no
published evidence yet that it makes Claude's work better. The one figure in the
[1.12.8 notes](changelog.md#1128) covers a single type of question and is not a measure of its
recall.

## Context and compaction

Claude Code compacts a long session by itself. The [handoff gate](../guardrails/handoff-gate.md)
and [context-guard](../context-guard/index.md) take another route: write the next steps down, then
start clean. If automatic compaction works for you, you do not need them.
