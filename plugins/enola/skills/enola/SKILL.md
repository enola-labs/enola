---
name: enola
description: Answer questions about how a codebase is structured from enola's graph instead of text search. What calls or depends on a function, type or package, what would break or need updating if it changed, how one part reaches another, what nothing uses, which rules govern a file, what depends on an endpoint, and what a change did to the architecture. Use before grepping for any of these.
---

# Enola: architecture before and after a change

Enola serves a deterministic map of the codebase over MCP: modules, symbols, routes,
storage, and how they depend on each other. Ask it instead of reconstructing structure
from file searches; a text search finds where a name is written and misses a package
that reaches it through another, a call through an interface, and a function passed as
a value.

## Which tool answers what

| Question | Tool | Without the MCP server |
|---|---|---|
| What depends on X, and what breaks if it changes? | `impact_analysis` | `enola impact --list 'X'` |
| Who calls X? What does X call? | `traverse` | `enola impact --list --max-depth 1 'X'`, add `--include-forward` |
| How does A reach B? | `find_path` | `enola flows --show 'POST /path'`, `enola flows --through 'X'` |
| How is this area wired? | `explore`, `query_facts`, `show_symbol` | jq over `.enola/facts.jsonl`, then read the file at the line |
| What does nothing use? | `find_orphans` | `dead-code` entries in `.enola/insights.json` |
| What is already wrong here: cycles, layer violations, hotspots, unused routes? | `query_insights` | `.enola/insights.json`, `enola --explain --summary` |
| Which rules govern this file? | `constraints_for`, `plan_check` | `enola plan <files>` |
| What does changing this endpoint reach? | `endpoint_impact` | `enola endpoint 'POST /path'` |
| Which functions do fixes keep changing? | `touched` | `enola touched` |
| Which symbol holds this line, and did a remembered one change? | `locate` | `enola locate` |
| Packaging or performance decisions | `package_metrics`, `analyze_performance` | `package-metrics` and `performance` entries in `.enola/insights.json` |

## Without the MCP server

When enola's MCP server is disabled or not configured, the `enola` CLI answers from the
same index. Use it the same way, before searching files:

- Flags go before the target: `enola impact --list 'X'`, not `enola impact 'X' --list`.
  A target is a substring of a fact name; narrow it with `'kind:symbol X'` or
  `'file:path/to X'`.
- `enola impact`, `enola flows` and `enola endpoint` snapshot first when the one on
  disk is stale. The files under `.enola/` are the last snapshot's: run
  `enola --generate` before reading them if the code changed since.
- `.enola/insights.json` is a list of findings with `source` (the explainer), `title` and
  `description`: `jq -r '.[] | select(.source=="cycles") | .description' .enola/insights.json`.
- `.enola/facts.jsonl` holds one fact per line with `kind`, `name`, `file`, `line` and
  `relations`: `jq -r 'select(.kind=="symbol" and (.name|endswith(".Foo"))) | "\(.file):\(.line)"' .enola/facts.jsonl`.
- `enola help <command>` lists a command's flags.

## Before and after a change

Before editing code whose blast radius is not obvious, run `impact_analysis` on it, and
pin a baseline with `set_baseline` once, if the session hook has not pinned one.

After a structural change, `generate_snapshot` then `diff_snapshot` shows what moved:
findings introduced or resolved, coupling added, symbols added or removed. A layer
crossed the wrong way, or coupling nobody asked for, is a reason to fix the change
before presenting it.

## The gate: `enola check`

`enola check` is the CLI and CI form of the same comparison, with a stable exit code. Run
it after structural changes and before reporting the work complete:

```sh
enola check
```

A bare `enola check` reports the delta and fails nothing. A repository that wants
enforcement names its policy, for example `enola check --fail-on=layers`. Use the policy
the repository already declares; do not add or change `--fail-on` on the user's behalf.

enola reports movement from a pinned baseline, not every existing problem. A finding no
policy enforced is evidence to show the user, not authorization to revert or refactor
unrelated code. Do not call a change architecturally clean when the check could not run
or its baseline was not comparable.

## Task skills

For a whole task, load the matching skill instead of improvising the workflow: the
review skill for reviewing a change or pull request, the test-plan skill for what to
test, the intent skill for writing or maintaining architecture rules, and the memory
skill for memories about code.

## When the executable is missing

If `enola` is not on `PATH`, say that the Enola CLI is required, point the user to the
repository's installation instructions, and verify with `enola doctor` once it is
installed. Never install or upgrade the executable without the user's approval.
