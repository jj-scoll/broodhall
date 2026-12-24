# Egress

<span class="badge badge-ask">ASK</span> before a command sends a secret, an outside email address or a phone number off the machine.

!!! why "Why it exists"
    A `gh` comment, a `curl` upload or an `aws s3 cp` hands text and files to a server you do
    not control, and you cannot take them back. Most of these calls carry nothing sensitive,
    and a prompt on every one would teach you to approve without reading. So the guard reads
    what is about to be sent and asks only when it holds a secret, an email address that is
    not yours, or a phone number, or when it cannot read the payload at all.

## What it catches

The guard looks at commands that send data off the machine:

- `gh` writes: `gh pr create|comment|edit|review`, `gh issue create|comment|edit`,
  `gh release create|edit|upload`, `gh gist create|edit`, and any `gh api` call.
- `curl` and `wget`.
- `aws s3 cp`, `mv` and `sync` that upload a local path to an `s3://` destination.
- Every MCP tool, for a **secret** only, whatever the tool is called, except this
  marketplace's memory tools, which stay on your machine.
- MCP tools whose name has a write verb in it (`send`, `create`, `update`, `add`, `reply`,
  `forward`, `upload`, `comment`, `post`, `edit`, `transition`, `batch`, `draft`), for email
  addresses and phone numbers as well. The match is on any part of the name, so some read
  tools count as writes too, such as `list_drafts` (draft) and `get_address_book` (add).
- `WebFetch`: the request goes to the URL's server, so the guard scans the URL, query string
  included, for a secret, an outside email address or a phone number. The `prompt` argument
  stays on your machine and is not scanned.
- `WebSearch`: the query goes to a search provider. The guard scans it for a secret only;
  an email address or phone number in a search is usually a lookup, not a leak.

It scans what the call carries: the command text (heredoc bodies included) and the local
files it uploads, such as a `--body-file`, `curl -d @file`, `-F key=@file`, `-T`,
`gh api --input`, release assets, gist files and the source of an `s3 cp`. For an MCP tool it
scans every string in the input, and a local file named under a key that has `path` or `file`
in it.

One call scans at most 4 MiB, each file once, because the scan takes about a second per MiB.
This holds for every file named under a `path` or `file` key, so an MCP tool handed a large
local file asks, whether or not it uploads it. PNG, JPEG, GIF and WebP files are told by
their first bytes and not scanned, so a secret written into one, or text behind such a header,
is not seen. A large PDF or archive still asks.

It asks when the scan finds:

| Finding | Asks when |
| --- | --- |
| A secret | the text or file holds a token or key in a known shape: the guard's own patterns (GitHub, AWS, Slack, npm, Anthropic, OpenAI, Google, private keys and others) and the [gitleaks](https://github.com/gitleaks/gitleaks) default rules (about 220 more provider formats, such as GitLab, Stripe, SendGrid and PyPI tokens), except its `generic-api-key` rule |
| An outside email address | the address is not yours (see below) |
| A phone number | the text holds a North American style number such as `555-123-4567` that you have not listed as yours. Numbers in a list, as in `for n in 288 653 1225 1273`, do not count |
| A payload it cannot read | a directory, a file over 4 MiB, more than 4 MiB of files and tool input in one call, a device or pipe file, or a path held in a variable the command does not set |

```text
ASK: this call sends data off the machine and the command text holds an outside email address (@acme-corp.test). Confirm with the user before running it.
```

The reason names the address's domain, never the address. The other findings read:

```text
ASK: this call sends data off the machine and the command text holds a phone number. Confirm with the user before running it.
ASK: this call sends data off the machine and the file /home/you/proj/notes.md holds a secret (GitHub token ghp_..6789). Confirm with the user before running it.
ASK: this call sends data off the machine and uploads the directory /home/you/proj, which the guard doesn't scan. Confirm with the user before running it.
```

A payload that does not exist yet, or that a pipe feeds to stdin, is blocked instead of asked
about. Claude is told to write it to a file and send that file in the next call, where the guard
reads it:

```text
BLOCKED: this uploads /home/you/proj/missing.csv, which doesn't exist yet, so the guard can't check what leaves the machine. Write it to a file in one call and send that file, by its full path, in the next call: the guard reads it then. No need to ask the user.
```

An MCP write tool gets the same kind of reply with its name in place of "the command text":
`... and the mcp__mail__send_message input holds an outside email address (@acme-corp.test).`
MCP tools, `WebFetch` and `WebSearch` reach this guard through the plugin's `WebFetch|WebSearch|mcp__.*` hook matcher.

## What passes

- Addresses that count as yours: the domain of your global `git config user.email` (and its
  subdomains), and anything in the `allowed_email_domains` option, either full addresses or
  `@domain` entries. See [Options](options.md).
- `noreply` addresses, the local part `git`, the `example.com`, `example.org` and
  `example.net` domains, and Teams chat-thread ids.
- A `gh`, `curl` or `wget` call with no address, number or secret in what it sends, and a file
  upload whose file holds none: `curl https://example.com`,
  `gh pr create --title t --body "plain text"`, `gh issue comment 5 --body-file notes.md` with a
  clean `notes.md`.
- `gh` reads such as `gh pr view`. MCP tools whose name has no write verb, unless they carry a
  secret.
- Image and systemd unit names that look like addresses, such as `logo@2x.png` and
  `getty@tty1.service`.
- `git push`: it sends commits, which you review as diffs, so this guard does not scan it.
  (Session links are a separate check: see [Session URLs](session-urls.md).)

This is a speed bump on the common routes, not a wall. It does not parse `aws s3api`, or a
send hidden inside `bash -c` or a script, and only email addresses and phone numbers count as
personal data here.

## Turning it off

Add `egress` to `disabled_guards` (or to `GUARDRAILS_OFF`, a comma-separated list). The
plugin's default list is empty, so this guard is on until you
change it. To keep it on and stop it asking about your own addresses, set
`allowed_email_domains` instead. See [Options](options.md).
