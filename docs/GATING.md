# Gating a change

enola compares the graph before a change with the graph after it and reports what the change did: findings it introduced or resolved, dependencies and calls it added, symbols it added or removed. Everything that was already there stays out of the report. You choose which of those findings may fail a build; out of the box, none do.

This page is the whole contract: what a verdict contains, where the check runs, and exactly what can fail it. For every flag and exit code see [CLI.md](CLI.md); to walk the loop once on a module small enough to read, follow [FIRST-CHANGE.md](FIRST-CHANGE.md).

## One change, one verdict

A helper added to `storage` imports the delivery layer. The code builds and every test passes. The dependency now points against the layer order the repository declared:

```
FAIL — 1 structural regression introduced.

Regressions (fail):
  - [layers] 1.00 — Layer violation: storage -> delivery
      import of notify

Policy: fail on new findings from [layers] at confidence >= 1.00.
```

Exit code `1` lets the agent fix the regression before it reports done, or lets a commit hook or CI stop it. Enola shipped with no opinion about your layers; it graded this crossing because the repository declared the order:

```yaml
# enola-intent.yaml
layers:                          # outermost first
  - {name: delivery, paths: ["web/**", "notify/**"]}
  - {name: api,      paths: ["api/**"]}
  - {name: storage,  paths: ["storage/**"]}
```

[`examples/layers-gate/`](../examples/layers-gate/) is the complete five-package example in one command. [What fails the build](#what-fails-the-build) explains every policy; [the full verdict](#what-the-verdict-tells-you) names the symbols and edges the change added.

## What the verdict tells you

A verdict you can't act on is just a red light. Here is the `storage`/`notify` run from the top of this page in full - verbatim output, nothing trimmed:

```
FAIL — 1 structural regression introduced.

Regressions (fail):
  - [layers] 1.00 — Layer violation: storage -> delivery
      import of notify

Policy: fail on new findings from [layers] at confidence >= 1.00.

What changed
  symbols      +1
  dependencies +1
  edges        +4  (imports +1, calls +2, declares +1)

Added (2):
  symbol     storage.LoadPrice                            storage/storage.go:11
  dependency storage -> layersgate/notify                 storage/storage.go:3

New coupling (4: imports 1, calls 2, declares 1):
  storage                                      --imports--> notify
  storage.LoadPrice                            --calls--> notify.SendReceipt
  storage.LoadPrice                            --calls--> storage.ReadPrice
  storage.LoadPrice                            --declares--> storage

New coupling is reported, not failed: an added call edge is what ordinary work
looks like. Inspect the list above if it is more than you expected.
```

Every line is the change, and nothing else. Five packages here, for readability - but on a 68,000-fact repository already carrying 268 findings it behaves identically, reporting the one thing this change introduced and none of the other 268. Long lists are capped at twelve entries with a `… N more` line; `--detail` prints all of them, `--json` emits the whole delta.

Note what the compiler had to say about that import: nothing. `go build ./...` is perfectly happy, `go vet` is silent, and no test fails - the file that introduces it looks entirely reasonable on its own. The defect is the edge, not the line, and the only thing it contradicts is an order you wrote down somewhere else.

Run the same change without naming a policy and you get the other half of the contract - the finding, and an explicit statement that nothing was enforced:

```
PASS — 1 new finding reported, nothing enforced: no policy set.

New findings (reported — no failure policy set):
  - [layers] 1.00 — Layer violation: storage -> delivery
      import of notify

No --fail-on policy is set, so nothing in this run could fail the build. These are
reported for you to judge. Enforce the ones you want enforced: --fail-on=layers
(`enola check --help` lists all 22).
```

A gate that enforces nothing has to *say* it enforces nothing. Silence there is indistinguishable from an all-clear, and that is the one failure mode a green exit code cannot report on its own.

### The same verdict, in plain words

`enola check --summary` writes the same verdict for a reader who does not know the vocabulary above: whether the change passes, what it changed, what got worse, what got better, what counts as neither, what the run could not see, and what to do next. `--summary --json` writes it as JSON. It grades nothing of its own, so the exit code is the verdict's whichever writer printed it. The storage change, enforcing the declared layers:

```
════════════════════════════════════════════════════════════
 Change summary: layers-gate
════════════════════════════════════════════════════════════

Result: fails
  Fails the build (layers).

What you changed
  Added 1 function or type.
  Changed the shape of 1 existing piece of code, such as a signature.
  storage now uses notify.

Got worse
  Fails the build. Code in the "storage" layer now depends on the "delivery"
  layer, which the layer rules forbid.
    at storage/storage.go
  storage.LoadPrice  (storage/storage.go:11)
    This function looks unused. Check it before deleting it: something may
    call it by name at runtime. (likely)

Got better
  Clears 1 piece of code that looked unused.

Neither better nor worse
  Nothing: everything that appeared or went away is counted above.

Could not see
  enola compares the structure of the code. It does not run it or its tests.

Next
  enola check
    Run it again once the problems above are fixed. Without --summary it shows
    every finding and every change.
```

Three rules keep it honest:

- **What was not fixed is not better.** A finding that was excused, exempted, or stopped being reported because a rule changed or its code moved out of what the rule covers goes under "Neither better nor worse", never under "Got better". A dependency chain that disappears because the same change made a loop is said to be the loop's doing.
- **What was not graded is not shown as graded.** On a declined run every section says "Not graded", and the reason is given in plain words: the enola version, the languages read or the ignore settings differed.
- **A hedge is printed.** A statement enola is less than sure of ends in `(likely)` or `(a guess)`, from the finding's own confidence.

## The loop

**Before a change**, your agent has the real structure of the codebase: a deterministic graph of modules, symbols, routes and storage, and how they depend on each other, extracted from source rather than inferred. It can look up what actually depends on the thing it's about to touch, instead of guessing from a grep.

**After a change**, enola grades what happened. It compares against the pinned graph and reports the delta: findings introduced or resolved, coupling added, symbols added and removed. It shows you everything the change actually did, and stays silent about everything that was already there.

It runs in three places, each usable on its own:

| | |
|---|---|
| **In your agent** | a hook grades each session and hands the verdict back, so the agent reports what it moved - or fixes its own regression - before telling you it's done |
| **In your shell** | `enola check` - reports the delta, and exits `1` on whatever `--fail-on` names |
| **In CI** | the same command, same exit code, on every pull request - or [`enola-action`](https://github.com/enola-labs/enola-action), which wires it to the pull-request base for you |

In CI, `--format=annotations --host=github` (or `--host=buildkite`) places each finding on its file and line in the pull request. For a [cluster](CLUSTERS.md#4-grade-a-change-across-the-seam), add `--repo=<member>` for the repository the pipeline runs in: its own evidence rows are annotated, with paths relative to its root, and findings in other members are named in a closing note instead of pointing at files the checkout does not have.

Add the CI gate from **[Enola Architecture Check on the GitHub Actions Marketplace](https://github.com/marketplace/actions/enola-architecture-check)**,
or start from the [complete workflow example](../examples/ci/architecture-gate.yml).

The whole loop, unedited - the change is reported and nothing fails, the same run under a stated policy fails on the layer it crossed, and the fix lets it through:

![enola check on the layers-gate example: a helper added to storage imports the delivery layer, the default run reports it and exits 0, --fail-on=layers fails the same change, and after the fix the re-run passes](images/layers-gate.gif)

<sub>Three runs of one command on the same change. `&& echo` never fires while the gate is red - and in the first run there is no gate to be red, which the output says out loud. Recorded from [`examples/layers-gate/`](../examples/layers-gate/) with [`docs/images/layers-gate.tape`](images/layers-gate.tape).</sub>

## What fails the build

Two separate things decide that, and confusing them is the fastest way to be surprised by this tool: **what enola finds**, and **what your policy fails on**. enola runs all twenty-four of its checks - it calls them **explainers** - on every single run. The policy picks which of their findings are allowed to set the exit code.

**Out of the box that policy is empty.** Every finding is reported, the run exits `0`, and the output says in as many words that nothing was enforced. Nothing breaks until you name what should break:

- code reaching across a layer order you declared, like storage talking straight to the delivery layer (`layers`)
- two modules that ended up depending on each other (`cycles`). A cycle that only lost members, held together by no edge the change added, is the same cycle smaller: it is reported as altered, not new, so deleting code from a tangle does not fail the gate
- a cross-repo seam nobody declared, or a declared one the graph never measured (`intent`)
- a single function or type that a large part of the codebase depends on (`god-class`)
- a function that nearly everything calls (`hotspots`)
- an import chain ten modules deep (`dependency-depth`)
- a function far more complicated than the rest of your code (`complexity-outliers`)
- a package that exports almost everything it contains, instead of a small surface (`exported-surface`)
- API routes that nothing in the code you loaded ever calls (`unused-routes`), including, in a multi-repo snapshot, a route a client called in the baseline that no client calls now
- outbound calls enola could not match to any route it loaded (`coverage`), each named in the finding's evidence by method, path, reason, file and line (the first eight; `enola coverage --unresolved` lists them all)
- messaging call sites without an AsyncAPI contract, and contract operations without detected code (`messaging-coverage`)
- which repositories in a cluster ended up depending on which (`crossrepo`)
- directories that look like vendored third-party code, reported so you can decide whether to ignore them (`vendored-candidates` — informational, so it can never fail a build)
- what `import yourpackage` executes in Python, and the package `__init__.py` files responsible for most of it (`import-closure` — the summary is informational; the barrels it names are gateable)
- packwerk packages whose code references a package they do not declare, or declare one their code never references (`packwerk`)

**enola holds itself to this.** This repository declares its own layer order in [`enola-intent.yaml`](../enola-intent.yaml) - six layers, entrypoint down to the fact model - and its CI runs `enola check --fail-on=layers` against it. Not `--fail-on=cycles`: enola is written in Go, where the compiler already refuses an import cycle between packages, so gating on one would enforce a rule the toolchain enforces first. The layer order is the part the compiler cannot see. Nothing but that file stops `internal/upgrade` importing `pkg/cli` today, and the build is green either way until something says otherwise.

**Why nothing is on by default.** enola used to fail on a new dependency cycle out of the box. A cycle is exactly measurable - Tarjan's SCC algorithm, no estimate anywhere - and that made it a tempting default. But *exactly measurable* is not the same as *unwanted*: Go's compiler forbids import cycles between packages outright, so a Go team's answer to the finding is usually "the compiler already has this covered"; a Rails app wires most of its graph at runtime, and two `app/` directories referencing each other is not something that community reads as a defect at all. A tool that arrives asserting otherwise spends its first impression being argued with, and the first thing those teams learn about it is which flag turns it off.

So enola states what it measured and stops there. The exception it makes for itself is the one above: an unenforced run must say it enforced nothing, because a silent green is exactly what a broken gate looks like.

**You choose which of the twenty-four can fail the build.** `--fail-on` takes their names as a comma-separated list (`enola check --help` prints all of them), and `--min-confidence` sets the floor within them. Two more things can fail it that are not findings at all:

- **scope spillover** - packages your change reached outside the area you declared with `--target`, gated with `--max-spillover=N`. A change can trip this with zero failing findings.
- **a gate that could not run.** A missing baseline or a bad flag exits `2`; a baseline that isn't comparable to the current code exits `3` and enola declines to grade rather than blaming your change. Neither is a judgement about the code, and neither is suppressed by `--warn-only`.

**Which of them can actually fail at the default floor: five.** `cycles`, `intent`, `constraints`, `layers` when the order is declared in `enola-intent.yaml`, and `final-inheritance` - a type deriving from a `final` type, which every compiler rejects - are the ones enola computes with certainty, so only they reach `1.00`. Everything else is an estimate measured against your own repository - "this file has unusually many dependents *for this codebase*" - and caps below `1.00` by design ([`MaxHeuristicConfidence`](../internal/explainers/common/common.go) is `0.95`). Naming an inferred explainer in `--fail-on` and nothing else therefore changes nothing at all; it needs `--min-confidence` too.

### Changing what counts

| You want | Run |
|---|---|
| The default: report everything, fail nothing | `enola check` |
| Fail on violations of a layer order you declared | `enola check --fail-on=layers` |
| Also fail on a cross-repo seam nobody declared, a declared rule breached, and new cycles | `enola check --fail-on=layers,intent,cycles,constraints` |
| Everything above, plus every explainer enola infers rather than proves | `enola check --fail-on=layers,intent,cycles,constraints,crossrepo,coverage,unused-routes,messaging-coverage,god-class,hotspots,dependency-depth,exported-surface,complexity-outliers,domain,query-loops,entry-points,dead-methods,package-metrics,dead-code,performance,import-closure,packwerk,final-inheritance --min-confidence=0.8` |
| Fail if the change spread outside the area you named | `enola check --target=internal/auth --max-spillover=0` |
| Enforce a policy you set, but only warn this time | `enola check --fail-on=layers --warn-only` |

That fifth row is a different question from the others. `--target` is you saying *"this change is about `internal/auth`"*; enola works out which packages depend on it, then reports any package your change touched that isn't in that group - something you edited that your own description didn't cover. Two snapshots can tell you what changed; only you can say what you meant to change.

<details>
<summary><b>Four things that will bite you</b></summary>

- **A run with no `--fail-on` cannot fail.** That is the default, and it is deliberate - but it means a CI job that pins a baseline, runs `enola check` and reports green has enforced nothing. The output says so in a line; a job that only reads the exit code will not see it.
- **`--min-confidence` lowers the bar; it doesn't raise it.** The default floor is `1.00`, which is already the strictest setting there is. `--min-confidence=0.8` makes the gate fail on *more*, not less.
- **Confidence is per finding, not per explainer.** `layers` is the one that catches people: violations of a layer order you *declared* score `1.00`, violations of a pattern it *recognised* score `0.80`. So on a repo with no declared layer order, `--fail-on=layers` changes nothing until you also pass `--min-confidence=0.8`.
- **A misspelled name is not an error.** It just never matches anything, so the gate goes quiet instead of complaining. `enola check --json` prints the policy that actually ran - compare it against what you typed.

The policy lives in flags, not in `mcp-arch.yaml`, so a pre-commit hook and a CI job can deliberately hold you to different standards.

</details>

### A failure with no failing finding

Scope is graded separately from findings, so a change can break the build having violated nothing at all. This run names no `--fail-on` whatsoever - the layer violation is reported and explicitly not enforced - and it still exits `1`, because the change touched a package its author never said it was about:

```
## Scope

**Reached beyond the declared scope.** 1 of 2 package(s) touched were predicted or declared, match ratio 0.5.

Spillover — touched but neither predicted nor declared:
  - telemetry

A package here was changed by something the declaration did not describe.
That is worth reading even when every finding is clean.

Predicted but not touched (usually fine — the change was narrower than its blast radius):
  - api
  - web
FAIL — 1 structural regression introduced.

Measurements over threshold:
  - [fail] 1 package(s) reached outside the declared scope

New findings (reported — no failure policy set):
  - [layers] 1.00 — Layer violation: storage -> delivery
      import of notify

No --fail-on policy is set, so no FINDING could fail this run — only the threshold
above grades it. These are reported for you to judge; enforce the ones you want
enforced: --fail-on=layers (`enola check --help` lists all 22).
```

The `--target` you declare is a claim about intent, and this is the gate holding you to it. Nothing here is a judgement about `telemetry` - the code may be perfectly good. It is a report that the change did something its own description didn't cover.

## Which tests to run

The same change that `enola check` grades also says which tests it can break. For Go,
`enola tests` reads the change against a base and prints the `go test` commands that
cover it, why each package runs, and how near each changed function is tested:

```sh
enola tests --base origin/main        # a branch against its base
enola tests --baseline                # everything since the pinned baseline
enola tests --diff change.diff        # a unified diff
enola tests --base origin/main --json # the same, for a script
```

In CI, run the commands from the JSON instead of `go test ./...`:

```yaml
- uses: actions/checkout@v4
  with:
    fetch-depth: 0 # the merge base has to be in the clone
- run: |
    enola tests --base "origin/${{ github.base_ref }}" --json > selection.json
    if jq -e '.no_command' selection.json > /dev/null; then jq -r '.no_command' selection.json; exit 1; fi
    jq -r '.commands[]' selection.json | while read -r cmd; do sh -c "$cmd" || exit 1; done
```

`commands` is `["go test ./..."]` when the whole suite has to run, and empty when no
test reaches the change. It is empty too when nothing changed; `empty` is `true` then,
and absent otherwise. A package of a nested Go module runs from inside it
(`go -C tools test ./p`), because the go command tests only the module it runs in. A
whole-suite run covers the root module, the modules the root `go.work` uses, and any
nested module the change touched; a nested module the root does not build with, such
as an example, runs only when the change is in it.

Only Go tests are selected. When the whole suite has to run and no Go module holds the
change, as in a repository with no Go at all, `commands` is empty and `no_command` says
why: run the repository's own test suite. A CI step that reads `commands` should fail
on `"full": true` with an empty `commands` rather than run nothing.

**The selection errs toward running more.** A Go test can only run code linked into its
test binary, so enola walks from the changed code to every test that reaches it and keeps
only the packages that link it. Anything it cannot place widens the run instead of
narrowing it:

- the package that changed always runs whole, and a change outside a declaration (a
  package-level var, a blank import) runs every package that imports it;
- go.mod, go.sum, go.work, and any file no rule recognises run the whole suite;
- testdata runs its owner package; an embedded file runs the package that embeds it and
  everything that links it;
- a test file changed only inside test functions runs just those functions, with `-run`.

Two settings in the repository's own `mcp-arch.yaml` narrow it, for files no rule
places. They name paths of that repository, so they are read from its root (or from a
config file named on the command line) and never from the config of the directory
enola started in: an MCP session, or `enola tests` run from elsewhere, does not carry
one repository's settings into another. `reads` names the test packages that read
them, and a change to one runs those packages instead of the whole suite. `ignore`
says no test reads them at all:

```yaml
test_selection:
  reads:
    - files: ["**/*.md"]
      packages: ["internal/docslint"] # walks the tree for Markdown
  ignore: ["CHANGELOG.md"]
```

A test that walks the repository for Markdown files is reached by every Markdown
change, and enola cannot see that from the code, so declare it in `reads` rather than
ignoring Markdown. Packages are directories from the repository root. A `reads` entry
naming a directory with no Go package is out of date, and a file it matches runs the
whole suite until it is fixed.

**What it misses.** A test that reaches code through a function passed as a value, through
reflection, or by starting a subprocess is not in the graph, so a change seen only that way
runs no test on its account. The own-package and importer rules cover most such cases; the
coverage lines ("only from far", "by no test") point at the rest. Measured against
mutation testing on three Go repositories, the selection caught every mutant while
running 24% to 46% of the suite's time.
