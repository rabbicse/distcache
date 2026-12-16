# Security policy

## Reporting a vulnerability

Report it through GitHub private vulnerability reporting:
<https://github.com/rabbicse/distcache/security/advisories/new>

Please do not open a public issue or pull request for a vulnerability.

Include:

- the version (`distcache-server --version`, or `INFO server`, field `distcache_version`);
- how you run the server (command line or config, with secrets removed);
- the steps that reproduce the problem, or a small program that does;
- what you expected and what happened;
- the impact you see.

## What happens next

- We acknowledge a report within 7 days.
- We aim to release a fix within 90 days of the report.
- We agree on a date for public disclosure with you. If the fix is ready
  earlier, disclosure happens earlier. We credit you in the advisory unless
  you ask us not to.

## Supported versions

The latest minor release line gets security fixes. Older lines do not.
Release notes are in [docs/release-notes.md](docs/release-notes.md).

## What counts as a vulnerability

Examples:

- Running commands, or reading or writing data, without the credentials the
  configuration requires.
- A way around protected mode, `enable-protected-configs` or
  `enable-debug-command`.
- A crash, hang or unbounded memory use that a remote peer can cause: a
  client, a master a replica follows, or a server `distcache-cli` talks to.
- A secret that appears in a log line, `INFO`, an error message, the process
  list or `CONFIG REWRITE` output when it should not.
- A data or secret file created with a mode that lets other local users read
  it.
- A weakness in the web console: cross-site request forgery, session
  handling, or access without a password.

Things that are known and documented are not vulnerabilities by themselves:
traffic on the plain port and the protobuf port is cleartext (use `tls-port`
for TLS), and a Lua script that loops forever
holds its locks (as in Redis). See [docs/threat-model.md](docs/threat-model.md).

## More

- [Security guide](docs/guides/05-security.md): credentials, limits and a
  hardening checklist.
- [Threat model](docs/threat-model.md): who we defend against, and the
  findings of the 2026-12-04 audit with their status.
