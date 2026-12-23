# Settings files

<span class="badge badge-ask">ASK</span> before Claude changes a Claude Code settings file.

!!! why "Why it exists"
    Claude Code's settings files hold the hooks and permission rules that every other guard
    depends on. A model that can rewrite them can switch the guards off, or grant itself the
    permissions it was refused. So a change to one is something you see first, even when an
    allow rule in the settings would have let the write straight through.

## What it catches

The target is `settings.json` or `settings.local.json` in one of these:

- a project's `.claude` directory;
- the session's `CLAUDE_CONFIG_DIR`, whatever its name;
- a directory right in your home whose name starts with `.claude`, such as `~/.claude`,
  `~/.claude-work` or `~/.claude-personal`.

The last two are the Claude config directories, the same ones whose credentials the
[Secret files](secret-files.md) guard protects. A command may name the session's as
`$CLAUDE_CONFIG_DIR`. A config directory with another name that this session does not use
is not covered.

A relative path counts from where the command started. Once a `cd`, `pushd`, `popd` or zsh
`chdir` shows up anywhere in the command (also `builtin cd`, `command cd`, `\cd` or `if cd`),
or `env -C`, `env --chdir` or `CDPATH` does, the guard can't be sure where it runs. From there on, a relative `.claude*` path is
also read as one in your home. `.claude-plugin` is left out of that, since every plugin repo
has one. When a segment starts with `cd` or `pushd` and a plain path, such as `cd /x` or
`cd ~/.claude-work`, relative paths after it are also read from there. A write inside a
`( ... )` subshell or `bash -c '...'` is not seen.

- **Edit, Write, MultiEdit and NotebookEdit** on one of those files. Symlinks are resolved,
  so a link that points at one counts.
- **Bash writes** to one: a redirect (`echo x > ~/.claude/settings.json`), `sed -i`, `tee`,
  `cp` or `mv` onto it, `rm`, `chmod`, an editor, or a script interpreter such as `python`
  whose command names the file next to a write. `find` counts when it runs `-delete` or a
  `-exec` of a writing command.
- **Interpreter scripts** of several lines (`python3 <<'EOF'`, `python -c`, `node -e`, `ruby -e`,
  `perl -e` and the like) are judged by what they write, where that can be read: every write,
  rename and removal goes to a plain string (or a name only ever set to plain strings), the
  script imports only common file and text modules under their own names, and it starts no other
  program. Then only the files written count, so reading a settings file and writing a report
  elsewhere passes. Otherwise, and for a script too long to read, any of these paths as a string
  in the script asks. This reading is a heuristic over the script's text, not a run of it. A path
  the script assembles from pieces, one inside a longer command string it hands to a shell, and a
  script kept in a file are not seen.

The reply is the same for every route:

```text
Claude Code settings files hold the hooks and permissions that guard every session. The user confirms each change the model makes to one.
```

The hook asks (`permissionDecision: ask`); the call waits for you and nothing is blocked
outright.

## Plugin hooks and mods

The same guard asks before Claude writes anything else that runs on every session:

- guardrails' own installed files, under a config directory's `plugins/cache/` and
  `plugins/data/`, including removing those directories, and a config directory's record of
  installed plugins (`plugins/installed_plugins.json`, `plugins/known_marketplaces.json`);
- a mod under a config directory's `dev-mods/`;
- the `hooks/` or `.claude-plugin/` of a skills-directory plugin,
  `.claude/skills/<name>/` in a project or your home;
- `claude plugin install`, `disable` and `uninstall` (and their short forms `i` and `remove`).

Reading these files, `claude plugin list` and `validate`, a skill's `SKILL.md`, other plugins'
installed files and a project's own `hooks/` directory pass. `/plugin` and Claude Code's
updater are not tool calls, so they never ask. Installing by hand in your own terminal does
not either. Putting a whole skill in place (`cp -r` or `git clone` into `.claude/skills/`) passes
too, hooks included: that is how skills are commonly installed, so review one before you do.

A command that asks and also reads a secret file or runs a SQL client is shown, and run if
you approve it, with the same masking it would get on its own.

## What passes

- Reading: `cat ~/.claude/settings.json` and `ls ~/.claude`.
- Edit or Write on any other file, such as `/tmp/notes.md`.
- `rmdir` of a config directory, which removes only empty directories, and `find` that
  neither deletes nor runs a writing command.

This is a speed bump, not a wall. The Bash check reads the command text, so a script written
earlier or a path assembled from variables gets past it.

## Turning it off

You cannot. This guard has no family name in `disabled_guards`, and the code never consults
`GUARDRAILS_OFF` for it: with `pii`, `raw-client-data`, `session-url`, `egress`, `git` and `sweep`
all off, an Edit of `~/.claude/settings.json` still asks. You can approve each ask when it
appears. See [Options](options.md).
