# Config gate

<span class="badge badge-block">BLOCK</span> a settings change that weakens the guards.

!!! why "Why it exists"
    The guards live in this plugin's `hooks/hooks.json`, and a settings file cannot edit that.
    But a settings file can switch the plugin off, turn guard families off through its options,
    or add hooks and permission rules that step around it. A model that can write
    `settings.json` could do any of those, so the gate compares each settings change with what
    the session started with and refuses the ones that loosen the guards.

## What it blocks

The hook runs on `ConfigChange` for the user, project and local settings files. It exits 2,
which keeps the session on its current settings, when the change does any of this:

- Sets `enabledPlugins` for `guardrails@<marketplace>` to `false`, or removes the entry.
- Adds a family to the plugin's `disabled_guards` option in `pluginConfigs`. An unset option
  is empty (every family on), so removing an empty option changes nothing.
- Turns the plugin's `observe` option on, so the optional guards only log.
- Adds an entry to the plugin's `allowed_email_domains` option. Removing one passes.
- Adds, changes or removes a `GUARDRAILS_*` or `CLAUDE_TOOLS_*` variable under `env`, `GUARDRAILS_OFF`
  included.
- Adds a `PreToolUse` or `PermissionRequest` hook. Such a hook can allow or rewrite a call
  the guards ask about, and a settings file cannot say which kind it is.
- Removes a `PreToolUse`, `PermissionRequest` or `ConfigChange` hook, or any hook with
  `onFailure: block`, or drops `onFailure: block` from one.
- Sets `disableAllHooks`, or sets `defaultMode` to `bypassPermissions`.
- Removes a `deny` or `ask` permission rule.

The gate judges the plugin options in any file it watches, including a user file that holds
only `pluginConfigs` while a project or managed file enables the plugin.

Claude Code shows nothing when a `ConfigChange` hook blocks a change, so the setting only
seems to be ignored until the next turn ends. The [receipt](receipt.md) then lists the file
and each reason. Deleting a settings file is judged the same way, as a change to an empty
file.

## What it reports

When a change newly allows a way for data to leave the machine, the change applies and the
hook exits 0. The [receipt](receipt.md) at the end of the turn lists the file and the new
rules. (It does not exit 1: the hook entry has `onFailure: "block"`, so any failure would
block the change.) Rules that do this include `Bash` with no pattern,
`WebFetch`, `Bash(curl *)`, `Bash(git push:*)`, `Bash(gh api *)`, `Bash(aws s3 cp:*)`,
`Bash(ssh *)`, interpreters such as `python` and `node`, and MCP tools whose names say send,
create, update or similar.

## How it decides

When a new session starts (not on resume, `/clear` or compaction) the hook saves a snapshot
of the user and project settings files, in
`$XDG_STATE_HOME/guardrails/config-gate/` (`~/.local/state/...` when unset). Later changes
are compared with the snapshot. A change that applies becomes the new snapshot; a blocked one
does not, so the snapshot keeps matching what the session runs. Claude Code stages some edits as `<file>.proposed-<id>` for review; those are
compared with their target and never written when blocked. A direct edit is already on disk
when the hook runs, so a block keeps this session on its old settings but the next session
loads the file.

## What passes

Changes to skills and managed settings, invalid JSON (Claude Code rejects it itself), and any
edit that keeps every guard. A file the hook cannot read blocks, and so does input it cannot
parse.

## Limits

- It is a tripwire. The [Settings files](settings-files.md) ask is the lock that stops the
  edit in the first place.
- `claude plugin uninstall guardrails` changes no settings file, so the gate does not see it.
- A session started after a blocked edit takes the weakened file as its snapshot, and an
  older session then compares its next change with that file.
- Without a snapshot, such as the first change before any session start, the file is taken as
  it is.
- With several sessions open, the change is reported to one of them, not to each.
- A block because the file cannot be read, or the hook's input cannot be parsed, leaves no
  receipt line.

The receipt is a `Stop` hook, so a change you make while Claude is idle is reported when
the next turn ends. The queued text has token shapes masked and long rules cut, and waits in
`<session>.notice` in the guard state directory.

## Turning it off

You cannot. It has no family name in `disabled_guards`. If the binary is not installed yet,
the launcher starts the install and waits up to 25 seconds (`GUARDRAILS_INSTALL_WAIT`, see
[Updating](../guide/updating.md#between-the-update-and-the-download)) for it to land. If it
lands, the gate checks the change. If not, or if the last install failed in the past 5 minutes, the
launcher blocks the change, like the other guards, unless
[`fail_open`](options.md#fail_open) is on. After an update, while only the new version's
binary is missing, it runs the previous version's binary instead.
