# Security

## Report a problem privately

Use GitHub's private form:
[Report a vulnerability](https://github.com/jj-scoll/broodhall/security/advisories/new). Only you
and the maintainer can see the report. You need a GitHub account.

If the form is not available, open an [issue](https://github.com/jj-scoll/broodhall/issues) that
says only that you have a security report. Leave the details out, and the maintainer will open a
private advisory with you.

Please do not put a working bypass, a secret or anyone's personal data in a public issue.

## What to report

- A tool call that a guard should have blocked, asked about or masked, and did not. Give the exact
  tool call and the version (`claude plugin list`).
- A way to make the launchers run a binary that is not the one the release committed.
- A secret that memory stored or sent without masking it, or a way for another user or a web page
  to read or change what memory holds. Use made-up values in the report.
- A checksum mismatch at install.

Some limits are known and written down. The guards read the text of a tool call and are not a
sandbox, so check the [residual risks](THREAT_MODEL.md#residual-risks) first. A new way to reach one
of those is still useful to hear about, and can go in a public issue.

## What happens next

- broodhall has one maintainer. There is no support contract, no bounty and no promised response
  time.
- A bypass that gets fixed becomes a named test, so that it cannot come back unnoticed. One that
  stays open goes in the threat model's residual risks, with a test that pins it as still open.
- The fix ships in the next release, and the [changelog](docs/guide/changelog.md) names it. You are
  credited in the advisory if you want to be.

## Supported versions

Only the latest release gets fixes. guardrails, memory and context-guard share one version number,
and nothing is backported. [Updating](docs/guide/updating.md) has the commands.

The rtk program is a separate project, [jj-scoll/rtk](https://github.com/jj-scoll/rtk), with its
own versions. It has no issue tracker of its own, so report a problem in it here.
