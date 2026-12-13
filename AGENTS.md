# AGENTS.md

Instructions for coding agents working in this repository. A person reviews and submits
everything you produce: follow [AI_POLICY.md](AI_POLICY.md) and
[CONTRIBUTING.md](CONTRIBUTING.md), which this file summarizes and does not replace.

enola is a Go CLI and MCP server that extracts a deterministic graph of a codebase's
structure and grades changes against a pinned baseline.
[ARCHITECTURE.md](ARCHITECTURE.md) explains how extractors, linkers, explainers and
renderers fit together.

## Build and test

```bash
go build -o enola ./cmd/enola
go test ./...
gofmt -l . && go vet ./...
golangci-lint run          # linter set in .golangci.yml; CI fails on any finding
```

Golden fixtures live in `internal/engine/testdata/repos/`. After a change that is meant
to move them, regenerate with `go test ./internal/engine -run TestGolden -update`, then
read the diff: every changed line must be one the change intended.

## Rules that are easy to miss

- **A missing edge beats a wrong one.** If you are unsure whether enola should draw a
  dependency, don't. A missing edge shows up as an unresolved count; a wrong one is
  invisible.
- **Extractor changes bump the cache.** A change to what an extractor
  (`internal/extractors/`) emits needs a `cacheVersion` bump in `internal/engine/cache.go` and an entry in
  `internal/cachecov`. Binders, signals and linkers need neither.
- **New or moved packages update `enola-intent.yaml`.** CI grades every pull request
  against the layer order declared there, and a package no path matches is silently
  unchecked.
- **A guard you add must fail once** before you trust it.
- **No secrets** in code, config or fixtures, and no new dependency without an issue
  that asks for it.

## Scope

- Work on the issue the pull request will close. Do not refactor, rename or reformat
  code the issue does not need.
- Check the fix tier on the issue (`fix-tier:0`, `1` or `2`) and run the verification
  [CONTRIBUTING.md](CONTRIBUTING.md#fix-tiers) gives for it.
- Do not edit the files `enola install` writes; they are regenerated:
  `.claude/rules/enola.md`, `.claude/skills/enola-*`, `.agents/skills/`,
  `.cursor/rules/enola.mdc`, `.github/instructions/enola.instructions.md`,
  `.opencode/enola.md`, `.opencode/plugin/`, `.pi/extensions/`.
- Leave these paths alone unless the issue is about them, and say so when it is:
  `.github/`, `install.sh`, `packaging/`, `.githooks/`, `pkg/install/`,
  `pkg/command/hook.go`, `enola-intent.yaml`, `.golangci.yml`, `go.mod`, `go.sum`.
  [AI_POLICY.md](AI_POLICY.md#security-and-sensitive-areas) says why.

## Before handing the change back

- Tests pass, and you ran them. Report the output you saw, not the output you expect.
- No invented functions, flags, paths, results or numbers in code, docs or the pull
  request description.
- The person you work for opens the pull request, using the template, with
  `Closes #<issue>`. Do not open pull requests, issues or comments yourself.

## Using enola on enola

This repository is indexed by enola. For questions about structure (what depends on X,
what calls it, what breaks if it changes, what nothing uses) use enola's MCP tools or
its CLI (`enola impact --list X`, `enola check`) instead of a text search; see
[docs/CLI.md](docs/CLI.md).
