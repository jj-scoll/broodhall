---
description: "Install the broodhall plugins for Claude Code: requirements, commands, and what each plugin downloads."
---

# Install

```
claude plugin marketplace add jj-scoll/broodhall
claude plugin install guardrails@broodhall
claude plugin install memory@broodhall
claude plugin install context-guard@broodhall
claude plugin install rtk@broodhall
```

Install only the plugins you want. guardrails, memory and rtk work on their own.
[context-guard](../context-guard/index.md) needs guardrails. It declares that as a
dependency, so `claude plugin install context-guard@broodhall` installs guardrails too.

Or inside a session, use the `/plugin` command and add the same marketplace and plugins.
Start a new session afterwards. Claude Code 2.1.339 and newer also load a new plugin into sessions
that are already open. Not checked with these plugins, which do part of their setup when a session
starts, so a new session is the sure way.

memory sends your tool calls to Anthropic to write its notes. Read
[Before you install memory](../index.md#before-you-install-memory) first.

The install of guardrails and context-guard says that some `userConfig` options are not set
yet. That is expected: the defaults apply until you change them.

## Requirements

### guardrails

- Linux or macOS, on amd64 or arm64. Those are the four `guardrails` archives the release
  publishes.
- `curl` and `tar` on your `PATH`. The launcher uses them to fetch and unpack the binary, and
  `sha256sum` or `shasum` to check it.

### memory

- Linux or macOS, on amd64 or arm64.
- On Linux, a glibc system (Debian, Ubuntu, Fedora and similar), glibc 2.35 or newer. musl
  systems such as Alpine are not supported, because the program is not static.
- On Linux, `xz` on your `PATH` (the `xz-utils` package on Debian and Ubuntu). macOS needs
  nothing extra.
- `curl`, `tar`, and `sha256sum` or `shasum`, as for guardrails.
- The `claude` command on your `PATH`, signed in. memory runs it to write its notes. Read
  [Privacy and redaction](../memory/privacy.md) before you install.

### context-guard

- Claude Code 2.1.317 or newer. It is a [mod](https://code.claude.com/docs/en/plugins/mods/overview),
  a plugin whose code runs inside Claude Code, and was not tried on older versions. Check yours
  with `claude --version`.
- The guardrails plugin, which Claude Code installs with it. Without guardrails the warn and
  block levels still work, but the clear after a handoff does not.

### rtk

- rtk from the [jj-scoll/rtk](https://github.com/jj-scoll/rtk) fork on your `PATH`. The
  plugin does not ship it. See [Install the rtk binary](../rtk/index.md#install-the-rtk-binary).
- For the command rewrite itself, guardrails with its [`rtk` option](../guardrails/options.md#rtk)
  on.

No other plugin states a minimum Claude Code version.

## Platforms

- **Linux and macOS** are supported, on amd64 and arm64. CI tests Linux amd64 and macOS arm64.
- **macOS.** The launchers download with `curl`, which does not set the quarantine attribute,
  so Gatekeeper does not stop the binary. If you download an archive yourself in a browser and
  point `GUARDRAILS_BIN` or `MEMORY_BIN` at what it unpacks, clear the attribute first with
  `xattr -d com.apple.quarantine <file>`.
- **Windows** is not supported. The release has no Windows archives, so on Windows the
  guardrails install fails and its guards block tool calls (see
  [`fail_open`](../guardrails/options.md#fail_open)), and memory stays off. Under WSL, Claude
  Code sees Linux and the Linux binaries are used; that is not tested.

## What gets downloaded

On its first SessionStart, and again at the first SessionStart after each plugin update, the
plugin downloads the static binary for its own version from this repo's GitHub release. The
download is a `guardrails_<os>_<arch>.tar.gz` of about 3.5 MB that unpacks to a binary of
about 9 MB. Its sha256 is checked (see [How a download is checked](#how-a-download-is-checked)),
then it is kept in the plugin's data directory under `bin/<version>/`, so a version is
downloaded once.

If the download fails, you see a one-line notice and the guards fail closed: tool calls are
blocked, with a message that says how to retry, until the binary installs. The next session
start tries again. To work unguarded meanwhile, turn on the
[`fail_open`](../guardrails/options.md#fail_open) option.

### memory

memory downloads differently, because it is large and must not hold up a session. At the
first SessionStart after install, and again after each plugin update, the launcher starts the
download in the background and the session goes on while it runs. The download is a
`memory_<os>_<arch>.tar.xz` of about 33 MB. It holds the program and three signed DuckDB
extensions, so nothing more is fetched later. Its sha256 is checked the same way as
guardrails', then it is kept in the plugin's data directory under `bin/<version>/`.

When the download finishes, the launcher starts the daemon, and it records the rest of that
session. The memory tools wait up to 25 seconds for the download at session start, so on a
slow link they may be missing until the next session. The context block at session start begins with
the next session. If the download fails, memory stays off
and says why in `memory.log` in the plugin data directory. It does not retry for an hour.
See [Troubleshooting](troubleshooting.md#memory-does-not-start).

### How a download is checked

The archive comes from the GitHub release. The sha256 it must have comes from somewhere else:
a `checksums.txt` in the plugin's own directory, which Claude Code fetched from the git
repository along with the launcher script. The release workflow commits that file in the
same push as the version number, after it has built the archives. The launcher hashes the
download with `sha256sum` or `shasum` and installs it only when the hash is the one in that
file.

| The plugin's `checksums.txt` | What the launcher does |
| --- | --- |
| is for this version and lists the archive, and the hash matches | installs the archive |
| lists the archive with another hash | installs nothing |
| is for another version (its `# version` line is not the `plugin.json` version) | installs nothing |
| has no line for the archive | installs nothing |
| is not there | checks against the `checksums.txt` in the release instead |

When the file is there, the launcher never reads the release's `checksums.txt`, so nothing in
the release can stand in for it. The file is absent only from a release cut by hand (see
[Release](../reference/release.md#manual-release)) and from versions older than this check.

What this proves: the archive is, byte for byte, one the release workflow built for the commit
you installed. Someone who can change a release's files, but not the repository's `main`
branch, cannot get a different archive past the launcher.

What it does not prove:

- That the repository itself is sound. Someone who can push to `main`, or change what the
  release workflow builds, controls both the archive and the hash. The launcher checks no
  signature. Newer releases also carry a signed build attestation, which you can check by
  hand with `gh` ([Verify a release](../reference/release.md#verify-a-release)); it shows
  which workflow run built the archive, not that the source was sound.
- That your copy of the plugin is the repository's. The launcher trusts the plugin directory
  Claude Code fetched.
- Anything, when the plugin has no `checksums.txt`. The release's own copy sits beside the
  archive, so it only shows that the archive arrived whole.
- That the binary is unchanged later. The check runs once, at install. For guardrails,
  [doctor](../guardrails/doctor.md) compares the binary at each session start with the hash
  recorded at install, a record kept beside the binary.

## Test a local build

Set `GUARDRAILS_BIN`, in the environment Claude Code runs in, to the path of a binary you
built. The launcher then uses that binary and skips the download.

```
CGO_ENABLED=0 go build -o guardrails ./cmd/guardrails
```

For memory, set `MEMORY_BIN` instead. The program needs cgo and the DuckDB extensions; see
[Build](../reference/build.md).

## Moving from the old jj-scoll marketplace

Earlier versions were installed from a marketplace named `jj-scoll`. That install keeps
working, but it stays on the version it has: updating it does not move it to `broodhall`. To move over,
remove the old marketplace, then add the new one:

```
claude plugin marketplace remove jj-scoll
claude plugin marketplace add jj-scoll/broodhall
claude plugin install guardrails@broodhall
```

Removing the `jj-scoll` marketplace also uninstalls the guardrails plugin installed from it
and deletes that plugin's saved options and data, so set any options you changed again with
`/plugin configure guardrails@broodhall`. The plugin keeps its name, `guardrails`; only the
marketplace it comes from changes. You can do the same from the `/plugin` interface.

The first session after the move downloads the binary again, and the per-session guard
state starts fresh. A cached copy of the old plugin may be left under `plugins/cache/jj-scoll`
in your Claude config directory; it is safe to delete.
