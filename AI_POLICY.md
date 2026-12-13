# AI contribution policy

**Last reviewed:** 2026-12-13 · **Maintainer:** [@dejo1307](https://github.com/dejo1307)

enola is built with AI coding agents every day, and contributions made with them are
welcome. This page says what that means for you as a contributor. It applies to pull
requests, issues, comments and discussions.

## Using AI is allowed, and you do not need to disclose it

Use any model, agent or tool you like, for any part of the work: reading the code,
writing it, writing tests, writing the pull request description. You do not need to say
that you did, or how much of the change came from a tool.

## You are accountable for what you submit

Disclosure is not required because it would not change anything: the person who opens
a pull request is responsible for every line in it, whoever or whatever typed it.

- **Know what it does.** Look over your change before you open the pull request, and be
  ready to answer questions about it. "The agent wrote it" is not an answer.
- **Run it.** Run the tests and the checks your change needs
  ([CONTRIBUTING.md](CONTRIBUTING.md#fix-tiers) says which). Paste output you ran,
  never output you expect.
- **Keep it in scope.** A pull request does what its issue asks. Unrelated refactors,
  renames or reformatting that a tool made along the way come out before you submit.

It does not have to be perfect. Every pull request is reviewed by a maintainer, who also
runs the benchmark corpus where a change needs it, and finishing a change together on
the pull request is normal. What the review cannot work with is a change nobody looked
at before sending it.

## What is not accepted

- **Made-up facts.** Functions, flags, APIs, dependencies, file paths, test results,
  benchmark numbers or links that do not exist or were not measured. enola's whole
  value is that its answers can be checked; contributions are held to the same rule.
- **Unverified output.** Generated code or docs submitted without running them.
- **Bulk or unsolicited changes.** Many small pull requests generated across the
  codebase, mass "cleanup" or "typo" sweeps nobody asked for, or issues filed from an
  automated scan without a person checking each one.
- **Autonomous submissions.** An agent may prepare a change, but a person reviews it
  and opens the pull request, issue or comment. Agents do not post to this repository
  on their own.

Pull requests that break these rules may be closed without a full review.

## Security and sensitive areas

- **Secrets.** Never commit tokens, keys or credentials, real or example. Check what
  your agent wrote into config files and test fixtures.
- **Dependencies.** A new dependency needs an issue first that says why. Do not add
  one because a tool suggested it.
- **Vulnerabilities.** Report them privately, as [SECURITY.md](SECURITY.md) describes,
  not in an issue or a pull request.

Some paths need extra care, because a mistake there reaches users or other
contributors directly. Change them only when the issue is about them, and say so in
the pull request:

| Path | Why |
|---|---|
| `.github/` | CI, release and dependency automation |
| `install.sh`, `packaging/` | what users download and run |
| `.githooks/` | runs on every contributor's machine |
| `pkg/install/`, `pkg/command/hook.go` | writes hooks and instructions into users' agent configuration |
| `enola-intent.yaml`, `.golangci.yml` | the gates themselves: loosening them makes a failing change pass |
| `go.mod`, `go.sum` | dependencies |

## For agents

Agents working in this repository read [AGENTS.md](AGENTS.md), which points back to
this policy and to [CONTRIBUTING.md](CONTRIBUTING.md).

## Questions and exceptions

Ask in [GitHub Discussions (Q&A)](https://github.com/enola-labs/enola/discussions/categories/q-a),
including to request an exception to anything on this page before you start. The
maintainer named above owns this policy.

## Changes to this policy

Changes go through a pull request like any other change, and update the date at the
top.
