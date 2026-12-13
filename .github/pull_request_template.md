Closes #

## What and why

<!-- What the change does, and why this way. One or two paragraphs. -->

## How I verified it

<!-- The issue's fix-tier label says what to run: CONTRIBUTING.md#fix-tiers.
     Paste output you ran, not output you expect. -->

- [ ] `go test ./...` passes
- [ ] fix-tier 1: `SAME` from the same-graph check in CONTRIBUTING.md
- [ ] fix-tier 2: a test or fixture that fails before this change and passes after, and the before and after output on the issue's public repository
- [ ] An extractor's output changed: `cacheVersion` bumped and an `internal/cachecov` entry added
- [ ] Touches `pkg/install/`, `pkg/command/hook.go`, `pkg/command/doctor.go` or `internal/hookstate/`: ran `ENOLA_E2E=1 go test -run TestStopHook_FiresInARealSession ./pkg/install/`, or says here why I could not

Tick only what applies.

## Before you submit

- [ ] I read the whole diff and can explain every change in it ([AI_POLICY.md](https://github.com/enola-labs/enola/blob/main/AI_POLICY.md))
- [ ] Nothing in it is outside the issue's scope
