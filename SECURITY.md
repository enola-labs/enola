# Security policy

## Reporting a vulnerability

Please report security issues privately, through GitHub's
[private vulnerability reporting](https://github.com/enola-labs/enola/security/advisories/new),
not in a public issue, pull request or discussion.

Include what you found, how to reproduce it, and the enola version (`enola --version`)
and OS. You will get an answer within a week. Once a fix is released, the advisory is
published and credits you unless you ask otherwise.

## Supported versions

Fixes go into the latest release. Upgrade with `enola upgrade` or the install method
you used.

## What is in scope

enola runs locally and reads the repositories you point it at. It writes into
`.enola/` in those repositories, into `~/.enola/`, and, when you run `enola install`,
into your agents' configuration.
Reports are most useful about:

- the installer (`install.sh`), `enola upgrade` and the release artifacts
- the hooks and instructions `enola install` writes
- `enola serve` over HTTP, including its `--root` guard
- reading or writing outside the paths above, or running code from an indexed repository

Findings in a repository enola indexed are that repository's issue, not enola's.
