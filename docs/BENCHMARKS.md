# Benchmarks

This page carries three kinds of evidence: a field measurement from real coding-agent
sessions, an A/B of the same agent with and without enola on code it has never seen, and
a repeatable fixed-corpus benchmark of enola's structural verdicts.

The fixed corpus is 128 public open-source repositories, measured with one binary by scripts
you can re-run. Its figures are from one `bench-all.sh` run on 2026-12-28, at extractor
version v1010, on enola at `fb970b67`. They move when the extractors do, so they describe
that build and not a released version. The cluster tables in section 4, the Kubernetes
before-and-after, the Metal links and section 6 are from the version or run they name.
Where a number is unflattering it is still here.

## Real-session usage

Between February and October 2026, the logs written by Claude Code and OpenCode
recorded 4,375 enola calls across 238 sessions of ordinary development. Nothing was
staged or re-run.

Claude Code used the latest Claude Opus version available at the time throughout.
OpenCode ran local 27B-class Qwen models throughout: Qwen 3.8 27B at the end of the
measurement period, Qwen 3.6 27B before it, and Qwen Coder earlier.

| | Claude Code | OpenCode | Total |
|---|---:|---:|---:|
| Sessions | 32 | 206 | **238** |
| enola calls | 774 | 3,601 | **4,375** |
| Tokens enola put into context | 389k | 3.7M | **4.1M** |
| Opening only the files named in each answer | 5.4× as much | 7.7× as much | — |
| Reading the full source represented by each session | 450× as much | 623× as much | — |
| Snapshot sessions whose source exceeded median active context | 27 / 27 | 178 / 183 | **205 / 210** |

The median call was about 220 to 250 tokens. Most graph lookups completed in tens of
milliseconds; generating a snapshot took a median of 1.3 to 3.1 seconds. The full-source
comparison applies to questions that need repository-wide structure. The named-file
comparison is the narrower floor: it assumes the agent already knew which files to open,
and prices only those files.

The payload and latency come from the agents' own logs. No harness records tokens per
tool call, so tokens are estimated as characters sent and returned divided by four. The
two source-reading columns use repository source sizes and each harness's observed
behaviour when reading files. They describe this workload; another developer's repositories,
models and working style will produce different numbers under the same accounting.

The [full field report](https://enola.tech/blog/what-enola-saves-in-real-agent-sessions)
breaks the result down by tool and by one- versus multi-repository sessions.

## Agent A/B on code the model has not seen

The field measurement records work that happened once. This one asks the same question
twice, through Claude Code headless (`claude -p`, Opus 5.5), on 2026-10-22 and
2026-10-23:

- **bare**: no MCP servers, no enola instructions, only the shell and file reading.
- **enola**: enola over MCP, installed with `enola install --hooks` the way a user
  installs it, and the prompt line "Use enola to answer this." Nothing else differs.

Each graded question ran five trials per arm. The final runs used extractor v441, the
build released as v0.4.34.

**The code.** Five repositories built for one real product: a Go backend, a Next.js web
frontend, an iOS app, an Android app, and a Go authentication library all four use. It is
the kind of code these tools are used on most: built for a product someone works on every
day, and never in a model's training data. That is what matters. On the public
repositories in the corpus below, Opus 5.5 already knows the code, and a question about
gitea measured its memory of gitea more than its investigation. The harness is public: see
[Reproducing](#reproducing).

**The keys.** Every graded question has an answer key built from the code before any
session runs, never from enola: a type-checking Go program, `go list`, import resolvers
for TypeScript and Kotlin, and reading. Where an arm disagreed with a key, the code was
read again. Every session is priced as if its prompt cache started empty, so run order
cannot make an arm cheaper. A session offered a tool or an instruction its arm should not
have is recorded and not scored.

### Where enola changed the answer

Questions that span the backend and its clients, asked the way someone responsible for
the whole system asks them. Exact final answers out of five trials per arm; cost, time
and steps are medians per session.

| Question | Exact, bare | Exact, enola | Cold $, bare / enola | Time, bare / enola | Steps, bare / enola |
|---|---|---|---|---|---|
| Community endpoints no client calls | 0 / 5 | 5 / 5 | 1.03 / 0.71 | 137 s / 58 s | 22 / 12 |
| Pro shop endpoints no client calls | 2 / 5 | 4 / 5 | 1.00 / 0.71 | 134 s / 63 s | 20 / 11 |
| Pro shop endpoints no client ever sends | 2 / 5 | 4 / 5 | 1.93 / 0.93 | 265 s / 102 s | 49 / 16 |
| What a merged feature did to the structure | 0 / 5 | 5 / 5 | 0.77 / 0.90 | 139 s / 161 s | 20 / 26 |
| **Total** | **4 / 20** | **18 / 20** | | | |

The scores are the agent's final answers, not enola's output. enola's analysis was
correct in all 20 enola trials, and both misses happened after it reached the agent. In
one, the agent wrote `PUT` for an endpoint enola reported as `DELETE`. In the other, it
decided that three dead inventory endpoints enola had reported were outside the
question's scope.

- **Dead endpoints across clients.** About 105 community and 121 pro shop routes, each
  matched by path and method against the web app and both mobile apps. Many calls have
  no literal to search for: a URL built in a conditional or from a base field
  (`` `${this.baseUrl}/${id}` ``), called with a query string, split over two lines, or
  sent through a client instance another file exports. The bare arm found every dead
  community endpoint and named four to six live ones dead in every trial, mostly the same
  ones. Its trials agreed with each other at 0.95 and were wrong in all five. Agreement
  is not correctness.
- **Never sent.** The harder form counts a call only if code a page or component reaches
  sends it. The bare arm used the right method, following each client method through the
  facade, stores and hooks to a page by hand, and one of its five sessions hit the 60-turn
  limit before answering. The enola arm read the `unreached_by_clients` finding and
  checked it in a few files.
- **A merged feature.** The backend and frontend at the commits before and after a
  feature merge of about 16,000 lines. The key holds 80 items: endpoints added, added
  endpoints the frontend does not call, new dependencies between backend packages, and
  frontend folders that joined an import cycle. The enola arm snapshotted both commits,
  read `diff_snapshot`, and was exact every time. The bare arm was one or two items off
  every time, each time naming an endpoint uncalled that the frontend calls, exactly the
  kind of mistake someone might act on. The enola arm's sessions ran 13 cents and 22
  seconds longer, and were the only exact answers.

### Where both arms were right

Where one search, one toolchain command or one script the agent writes can answer the
question, Opus with a shell is already right, so these questions compare cost and time.
enola was cheaper and faster on the first two. On package metrics it returned the right
numbers and the agent recomputed them anyway; the database question is outside what
enola detects.

| Question | Exact, bare / enola | Cold $, bare / enola | Time, bare / enola |
|---|---|---|---|
| Import cycles in web and Android | 5 / 5, 5 / 5 | 0.56 / 0.40 | 94 s / 49 s |
| Screens an endpoint change breaks | 5 / 5, 5 / 5 | 0.88 / 0.83 | 146 s / 100 s |
| Packages in the zone of pain | 5 / 5, 5 / 5 | 0.28 / 0.34 | 27 s / 35 s |
| The most important wasted database work | 5 / 5, 5 / 5 | 0.60 / 0.91 | 55 s / 99 s |

- **Cycles.** Both arms were exact every time. The bare arm wrote and ran its own import
  resolvers for TypeScript and Kotlin; with enola the same answer cost about 30% less and
  took half the time.
- **Screens an endpoint change breaks.** The chain from the handler to its screens is
  short and named the same way in every app, so both arms followed it. enola gave the
  endpoints and their client files at once, which took about a third off the time.
- **Package metrics.** With every definition spelled out, the question became one Go
  program over `go list` and `go/parser`. The enola arm called `package_metrics`,
  received the correct numbers, then wrote that program anyway and answered from its own
  output.
- **Wasted database work.** The answer is one uncached query that middleware runs on
  every request. enola's performance analysis looks for queries inside loops, so it had
  nothing to report, and the agent used it only to navigate.
- **Lookups, change plans, questions with a literal to search for, and questions a
  toolchain answers** (callers of a function, a package's dependents through `go list`,
  unused names through a grep loop), at one trial per arm in an earlier round: both arms
  were right, and bare was usually cheaper.

The screens and package-metrics questions were narrowed until they could be keyed
exactly: one handler with a short chain, one metric over one Go module. What was left was
the size of a script, so those runs measure whether the agent can write that script.

### Two open questions, asked as typed

Asked across all five repositories with no answer format and no key, three trials per
arm, and judged by tracing every claim in every reply to the code. Medians per session.

| Question | Cold $, bare / enola | Time, bare / enola | Steps, bare / enola |
|---|---|---|---|
| The most important performance issue for the whole system | 0.53 / 0.58 | 68 s / 60 s | 13 / 10 |
| The most important thing to do in each repository, from package metrics | 1.00 / 0.56 | 194 s / 59 s | 24 / 7 |

Every performance claim in both arms held. The bare arm gave the same answer three times,
the per-request query above. The enola arm gave two different real issues, ranked by the
client traffic enola reports, and neither arm found the other's. On package metrics the
enola arm's pick per repository barely moved while the bare arm's varied, but the bare
arm, reading source, found true things no tool reports. In two of three trials the enola
arm explained an import cycle by a barrel file that does not exist.

### What this shows, and what it does not

- **One system.** Go, Next.js, Swift and Kotlin. A Rails monolith or a Python backend
  with a Vue frontend exercises other extractors, of other maturity, and a missed idiom
  becomes a wrong answer.
- **One model.** Opus 5.5, chosen as the strongest model in daily use rather than one
  that would flatter enola. Smaller models are not measured yet.
- **The enola arm was told to use enola.** Whether an agent reaches for it unprompted is
  not measured here.
- **A deterministic analysis does not make a deterministic agent.** enola returned the
  same result in every trial, and the agent still mistyped, omitted or recomputed parts
  of it.

About 150 sessions and $125 of model usage, priced cold. The full write-up, with each
question's wording: [Claude Code benchmark: Enola on code the model had never
seen](https://enola.tech/blog/benchmarking-enola-on-code-the-model-never-saw).

## What is measured, and why these six things

A code graph for agents is usually benchmarked on retrieval: how few tool calls,
how few tokens, how fast the agent finds the right file. The field measurement above
answers those questions for the workload that occurred. The fixed corpus below asks
whether the structural verdict an agent receives can be believed.

Its timings are the engine's own snapshot `duration` rather than wall-clock. The sweep
passes `--memstats`, which forces a full GC before reporting its figures, and on a
kernel-sized heap that is a few hundred milliseconds of process time no user pays.

The questions below are the ones that decide whether a *structural verdict* about
your change can be believed:

| | The question | Why it cannot be skipped |
|---|---|---|
| **1** | Does the same commit produce the same graph? | A diff between two snapshots is meaningless if the snapshots are not reproducible |
| **2** | When something regresses, is exactly that reported? | A gate that also reports pre-existing problems gets switched off in a week |
| **3** | Of the cross-repo edges that exist, how many are found — and are the misses shown? | A resolved-only count is advertising |
| **4** | Does it finish on a real repository? | If it can't parse a real codebase, there's nothing to report on |
| **5** | Does an agent, given the tool, actually avoid shipping the regression? | The honest test of the whole idea |
| **6** | Does a framework question get the right answer, and does a miss say why? | A graph can grow while the answer an agent asked for gets worse |

Axes 1–3 have no counterpart in a retrieval benchmark, because you cannot report a
delta without a baseline, and you cannot report a miss without knowing what a hit
would have been.

## The corpus

128 repositories, 538,897 source files parsed of 902,768 seen, 10,697,167 facts carrying 32
distinct language tags (Ansible, Avro, C, C++, C#, Dart, dbt, F#, Go, HCL, Helm, Java,
Kotlin, Kubernetes, Markdown, Metal, PHP, Python, Razor, Rego, Ruby, Rust, Scala, SQL,
Stimulus, Swift, TypeScript, VB.NET, XAML, gRPC, OpenAPI, and enola's own intent pages).
Public open-source only: every row is a repository you can clone and re-run.

**128 of 128 reproduce** — identical `snapshot_id` and identical
`facts.jsonl` hash across a cold run and two warm ones, i.e. across cache states.

**And 81 of 81 reproduce across separate sweeps**, measured when 0.4.0 was validated:
that sweep ran twice, forty minutes apart, and every repository's `facts.jsonl` was
byte-identical between the two runs. That is a stronger claim than the one above, which compares
three runs inside a single sweep: it holds across process lifetimes and a machine
whose memory and page cache had moved on. One caveat stated rather than hidden —
`snapshot_id` covers the fact stream, not the receipt's `file_hashes` list, so this
result says nothing about that field's stability.

This is one sweep, not a sum of several, so every measured number in sections 1 to 5 comes
from the same run of the same binary, pinned as the v1010 baseline on 2026-12-28. The
ratchet, Laravel and cross-repo tables and section 7 come from the `bench-all.sh` run that
sweep belongs to. A passage that names an earlier version describes that version.

**From v776 to v1010 the corpus moved to its current upstream heads, and that is most of
the growth.** Facts rise from 9,319,931 to 10,697,167. Three separate things add up to it,
and a sweep pinned at each step tells them apart. Leaving out enola's own repository, which
moves with every version:

- **The extractors, on an unchanged corpus: +272,863 facts** (v776 to v890, 123
  repositories, all but cognee and cognee-rs at the same commit). C and C++ are most of it:
  the kernel alone gains 200,621, from references in files outside any function (v786) and
  from its headers and includes (v874).
- **The corpus itself: +1,048,835 facts.** Every repository was pulled to its upstream head
  at v899. gitlab brings 159,755 of them, gauzy 134,047 and thingsboard 73,011. The step
  holds eight extractor versions as well (v892 to v899), so a small part of it is theirs.
- **Four repositories joined: 43,400 facts.** komga and spring-petclinic-kotlin, Kotlin on
  Spring, at v826; FastHub and retrofit, Java clients of an HTTP API, on 2026-12-28.

The extractor versions after the refresh, v900 to v1010, add 9,195 facts on the same 123
repositories, 1,978 of them in cognee, whose commit moved. Most of what they do is not a new
fact but an edge between two that were there: a call that reaches the method it names, where
it used to end at a name. Only bitnami-charts and argocd-example-apps keep the `facts.jsonl`
they had at v776.

**From v650 to v776 eleven repositories joined, and test code left the graph.** The totals
hide both, because they nearly cancel: 9,318,822 facts then, 9,319,931 now.

- **Eleven repositories bring 525,686 facts.** kubernetes 226,681 (v664). vapor, ios-oss,
  pixelfed, mall, kotlinconf-app and duckdb 222,608 (v703). inferno, gpuimage3, satin and
  llama.cpp 76,397 (v776), for [Metal](#metal).
- **The 113 from before lose 524,577 facts and 53,895 parsed files.** 110 of them are at the
  commit the v650 sweep measured; only enola, cognee and cognee-rs moved. Most of the loss is
  test code, read for its test references instead of indexed as production code: PHP (v675,
  -162,793 facts), Rust (v680, -143,441), Java (v679, -87,611), TypeScript under `test/` and
  `tests/` (v737 and v743, -77,974) and Kotlin (v675, -11,285). Each figure is the whole
  movement of that language from v650, so other changes are in it too. rust-lang/rust alone
  loses 29,546 files. test_ref rises by 43,419.
- **C and C++ test trees left at v724**, and the linux kernel still gains 10,973 facts over
  the period.
- **Only giraffe keeps a byte-identical `facts.jsonl`.**
- **Routes fall by 1,315 on the same 113.** WordPress hooks fall by 1,987 when PHP tests
  leave (v675), and cognee-rs loses its 73 because its own commit removed its HTTP server.
  Added: 426 Nextcloud app routes (v720), 306 of GitLab's engine routes (v664) and 108
  SvelteKit routes of applications in workspace packages (v688).

**From v481 to v511 the corpus did not move, and the extractors did.** 105 of the 107
repositories are at the commit the v481 pin measured; only cognee and enola moved. The
other 105 keep every fact's identity, and only giraffe keeps a byte-identical
`facts.jsonl`, because symbols gained fields again: `span_start` where a decorator or
attribute sits above a declaration (v500), and `nested`, the named functions inside a
symbol that have no symbol of their own (v511). What moved in count, by cause:

- **1,908 fewer files parsed.** JavaScript `*.test.js` and `*.spec.js` files and every
  script under `__tests__/` are test code now, read for their test references rather than
  indexed as production code (v486, v491): shopware 1,178 files, chatwoot 352, vite 186.
  test_ref rises by 1,962.
- **Python +4,439 facts.** A function nested in a function or method is a symbol (v510):
  airflow +862, spark +806, saleor +561, django +370, and cognee's own commit.
- **Rust +2,713 facts**, 2,397 of them in rust-lang/rust, nearly all file-scope references
  from the type-reference work (v501 to v507). The same work removed three
  `#[test_case]` functions from rust's `tests/ui`, which are test code.
- **1,149 more routes**: React Router pages (v484, v492, 401 routes across seven
  repositories), and graphql-ruby's `mount_mutation` fields (v490, gitlab 81 to 845).

**v481 versions every symbol, and changes nothing else.** Symbols now carry the line
their declaration ends on and a `body_hash` of the source between, so a record kept about
a function can tell whether the function changed since. That puts new fields on almost
every fact, so only giraffe, an F# repository whose line scanner measures no spans, keeps
a byte-identical `facts.jsonl` against the v474 pin. Every one of the 103 repositories
whose commit did not move keeps every fact count, per kind and per language. The four
that moved are cognee, excalidraw, vite and enola itself, and their own commits account
for the +4,206 facts.

**Seven repositories joined at v474**, the ones [section 7](#7-framework-questions-are-the-answers-right)
grades framework answers on: medusa, nhost, directus, vite, tailwindcss,
cypress-realworld-app and vite-tailwind-graphql, 226,076 facts between them. Against the
v465 pin, 51 of the 99 repositories both hold produce a byte-identical `facts.jsonl`, and
12 more keep their fact counts while edges inside them move. Of the 36 whose counts move,
the large drops are one change: Cypress specs (`*.cy.*`) are test code now, so spartacus
loses 1,129 facts and taiga-ui 518 from files that were indexed as application code. The
rises are mostly Tailwind tokens and the components that use them (supabase +490), and
imports through a Vite alias that used to be recorded as external packages (airflow's
UI: 1,137 imports now reach its own modules).

The five before them, VS Code, Django, OkHttp, Gin and Alamofire, joined at v465 as the
repositories a published code-graph comparison measured on.

**Ruby grew from four repositories to thirteen**, which is what surfaced the Rails
work described below. The four it had — gitlab, discourse, chatwoot, solidus — shared
one shape between them, a single application with a single root `config/routes.rb`,
and three defects hid behind that. See [the Ruby rows](#ruby--rails).

**PHP grew from eight repositories to twelve**, and the four are Laravel applications.
The one Laravel repository it had, cachet, is since 3.x an application shell whose
controllers and models live in a vendored package, so nothing in the corpus could show
whether a Laravel route reaches a model. See [the Laravel rows](#php--laravel).

**TypeScript has nearly caught up with C**: 2,297,465 facts against 2,334,401 (almost all of
C is the Linux kernel). The .NET family is 1,202,693 facts tagged C#, VB.NET, F#,
Razor/Blazor or XAML, and C# alone 1,030,066. Dart is 854,902, Ruby 677,911, C++ 455,689 and
Go 415,804. Every figure in this paragraph counts facts by **language tag**, not by
repository: a per-language section below totals everything its repositories contain, which
is a larger and different number.
See [the .NET rows](#net) below.

| Repository | Language | Files parsed | Facts | Cold | Warm |
|---|---|---|---|---|---|
| linux | c | 61,112 | 2,327,970 | 197.0s | 53.5s |
| gitlab | ruby | 67,725 | 718,609 | 61.1s | 32.7s |
| runtime | csharp | 23,496 | 582,071 | 49.2s | 27.5s |
| dart-sdk | dart | 17,598 | 513,543 | 28.2s | 11.6s |
| vscode | typescript | 11,843 | 452,216 | 30.4s | 14.7s |
| roslyn | csharp | 18,081 | 388,983 | 18.4s | 11.7s |
| rust | rust | 8,447 | 268,517 | 20.2s | 8.5s |
| gauzy | angular | 14,025 | 262,603 | 17.2s | 8.4s |
| grafana | go | 12,851 | 253,741 | 19.6s | 8.0s |
| kubernetes | go | 10,038 | 227,468 | 13.8s | 6.1s |
| flutter | dart | 7,389 | 217,633 | 15.0s | 6.2s |
| thingsboard | java | 8,383 | 210,155 | 9.3s | 5.1s |
| spark | scala | 5,722 | 185,459 | 12.0s | 7.0s |
| discourse | ruby | 15,391 | 184,386 | 15.6s | 7.9s |
| shopware | php | 17,787 | 178,364 | 11.9s | 7.3s |
| flutter-packages | dart | 4,136 | 154,127 | 11.1s | 5.4s |
| duckdb | cpp | 4,864 | 151,004 | 14.7s | 4.5s |
| openproject | ruby | 13,638 | 137,882 | 13.4s | 7.5s |
| ente | dart | 5,180 | 123,869 | 8.3s | 3.2s |
| medusa | typescript | 10,356 | 120,855 | 19.5s | 9.4s |
| airflow | python | 14,355 | 115,261 | 15.2s | 5.6s |
| bitwarden-clients | typescript | 6,250 | 108,618 | 7.2s | 3.9s |
| supabase | typescript | 8,333 | 107,305 | 12.2s | 4.2s |
| superset | python | 4,934 | 87,928 | 8.8s | 3.2s |
| nextcloud-server | php | 5,330 | 83,498 | 5.3s | 2.7s |
| pekko | scala | 1,831 | 79,458 | 3.0s | 2.2s |
| spartacus | angular | 7,035 | 79,119 | 5.4s | 3.1s |
| angular | angular | 5,389 | 78,912 | 6.3s | 3.3s |
| orchardcore | razor | 9,373 | 78,703 | 9.5s | 3.5s |
| llama.cpp | cpp | 2,925 | 75,860 | 8.0s | 2.3s |
| deno | rust | 1,848 | 74,391 | 6.7s | 3.0s |
| dbt-core | rust | 2,908 | 73,194 | 5.1s | 2.4s |
| fsharp | fsharp | 2,006 | 71,692 | 2.7s | 1.8s |
| nhost | typescript | 5,564 | 70,128 | 6.6s | 2.9s |
| avalonia | xaml | 4,157 | 68,626 | 3.3s | 1.8s |
| bitnami-charts | helm | 3,842 | 63,711 | 2.6s | 2.3s |
| dubbo | java | 2,878 | 60,888 | 2.5s | 1.9s |
| appflowy | dart | 2,426 | 58,366 | 2.8s | 1.4s |
| lila | scala | 2,380 | 58,082 | 3.6s | 2.0s |
| monica | php | 5,029 | 56,866 | 3.0s | 1.8s |
| cal.com | typescript | 4,927 | 56,217 | 5.1s | 2.0s |
| gmsh | cpp | 1,886 | 55,132 | 4.9s | 1.5s |
| chatwoot | ruby | 4,779 | 52,806 | 4.0s | 2.4s |
| bitwarden-server | csharp | 4,615 | 52,221 | 3.1s | 2.0s |
| peertube | angular | 2,697 | 47,063 | 15.0s | 13.6s |
| cognee | python | 3,004 | 46,890 | 6.0s | 1.9s |
| powershell | csharp | 1,305 | 43,364 | 2.6s | 1.4s |
| gitea | go | 2,381 | 43,162 | 2.9s | 1.3s |
| mudblazor | razor | 3,385 | 42,074 | 2.1s | 1.0s |
| immich | dart | 2,222 | 41,851 | 2.7s | 1.1s |
| rails | ruby | 2,704 | 40,468 | 2.6s | 1.6s |
| mcp | csharp | 3,372 | 39,955 | 2.8s | 1.7s |
| flarum | php | 3,305 | 39,272 | 2.4s | 1.4s |
| directus | vue | 2,951 | 39,153 | 2.5s | 1.3s |
| taiga-ui | angular | 3,054 | 38,646 | 2.3s | 1.3s |
| flutterfire | dart | 1,265 | 37,528 | 3.0s | 1.3s |
| angular-components | angular | 2,286 | 33,639 | 2.1s | 1.2s |
| mastodon | ruby | 3,539 | 33,095 | 2.9s | 1.5s |
| ios-oss | swift | 1,578 | 32,878 | 7.1s | 1.7s |
| saleor | python | 2,602 | 32,764 | 3.4s | 1.0s |
| jellyfin | csharp | 1,934 | 28,745 | 1.2s | 0.8s |
| wordpress | php | 2,183 | 28,176 | 3.2s | 1.6s |
| cognee-rs | rust | 1,013 | 25,959 | 3.8s | 1.3s |
| zio | scala | 1,382 | 25,840 | 1.5s | 0.9s |
| firefly-iii | php | 1,887 | 25,745 | 1.5s | 0.6s |
| enola | go | 1,167 | 23,293 | 11.1s | 1.1s |
| koel | php | 1,927 | 23,084 | 1.2s | 0.7s |
| drift | dart | 952 | 21,629 | 1.4s | 0.7s |
| komga | kotlin | 1,369 | 20,949 | 1.2s | 0.6s |
| pekko-http | scala | 918 | 20,691 | 0.9s | 0.7s |
| mall | java | 620 | 20,541 | 0.6s | 0.5s |
| files | xaml | 1,391 | 19,882 | 1.1s | 0.6s |
| pixelfed | php | 1,708 | 19,100 | 5.3s | 0.6s |
| fasthub | java | 736 | 18,965 | 0.7s | 0.4s |
| django | python | 792 | 18,171 | 4.2s | 1.2s |
| fastlane | ruby | 1,101 | 16,741 | 2.1s | 0.7s |
| spotube | dart | 626 | 15,600 | 0.8s | 0.5s |
| solidus | ruby | 2,335 | 14,730 | 1.5s | 0.8s |
| bookstack | php | 1,265 | 14,230 | 1.3s | 0.6s |
| excalidraw | typescript | 1,322 | 14,161 | 2.0s | 0.7s |
| http4s | scala | 481 | 13,231 | 0.6s | 0.4s |
| openwhisk | scala | 428 | 12,991 | 0.7s | 0.5s |
| vite | typescript | 1,441 | 12,861 | 2.2s | 0.8s |
| crates-io | rust | 852 | 12,374 | 0.9s | 0.5s |
| tokio | rust | 523 | 11,830 | 0.6s | 0.3s |
| ngrx | angular | 1,079 | 11,801 | 0.9s | 0.5s |
| dashboard | angular | 688 | 10,707 | 1.0s | 0.4s |
| localsend | dart | 433 | 10,528 | 0.7s | 0.3s |
| satin | swift | 592 | 8,123 | 0.9s | 0.3s |
| okhttp | kotlin | 445 | 8,055 | 0.6s | 0.4s |
| rubygems.org | ruby | 1,303 | 7,688 | 0.7s | 0.4s |
| csharp-sdk | csharp | 567 | 6,108 | 0.5s | 0.3s |
| gitbucket | scala | 242 | 5,985 | 0.4s | 0.3s |
| nextcloud-collectives | php | 395 | 5,960 | 0.5s | 0.3s |
| getdp | cpp | 194 | 5,520 | 0.8s | 0.2s |
| prometheus-helm-charts | helm | 826 | 5,396 | 0.6s | 0.5s |
| tailwindcss | typescript | 306 | 5,151 | 0.8s | 0.3s |
| kotlinconf-app | kotlin | 279 | 5,074 | 0.4s | 0.2s |
| isowords | swift | 301 | 4,932 | 0.5s | 0.2s |
| nowinandroid | kotlin | 300 | 3,951 | 0.4s | 0.3s |
| eshop | csharp | 610 | 3,936 | 0.4s | 0.3s |
| microservices-demo | k8s | 204 | 3,902 | 0.3s | 0.2s |
| kubeflow | k8s | 1,099 | 3,725 | 1.2s | 0.9s |
| elk | vue | 402 | 3,691 | 0.3s | 0.2s |
| vapor | swift | 239 | 3,360 | 0.4s | 0.2s |
| grape | ruby | 249 | 3,335 | 0.3s | 0.2s |
| lobsters | ruby | 587 | 3,248 | 0.5s | 0.2s |
| retrofit | java | 228 | 3,203 | 0.8s | 0.3s |
| ngx-admin | angular | 255 | 2,816 | 0.3s | 0.2s |
| activeadmin | ruby | 298 | 2,664 | 0.3s | 0.2s |
| alamofire | swift | 66 | 2,623 | 0.5s | 0.2s |
| podinfo | k8s | 216 | 2,609 | 0.3s | 0.2s |
| nextcloud-contacts | php | 199 | 2,436 | 0.4s | 0.2s |
| trading | scala | 144 | 2,166 | 0.2s | 0.1s |
| ng-alain | angular | 143 | 1,922 | 0.2s | 0.1s |
| cypress-realworld-app | typescript | 136 | 1,881 | 0.2s | 0.1s |
| devise | ruby | 177 | 1,393 | 0.2s | 0.1s |
| gin | go | 67 | 1,266 | 0.1s | 0.1s |
| giraffe | fsharp | 48 | 1,253 | 0.1s | 0.1s |
| gpuimage3 | swift | 225 | 1,196 | 0.2s | 0.1s |
| inferno | swift | 76 | 377 | 0.2s | 0.1s |
| grpc-web-example | grpc | 15 | 356 | 0.1s | 0.1s |
| spring-petclinic-kotlin | kotlin | 26 | 283 | 0.1s | 0.1s |
| sveltekit-realworld | svelte | 45 | 240 | 0.1s | 0.1s |
| cachet | php | 30 | 184 | 0.1s | 0.1s |
| argocd-example-apps | k8s | 78 | 168 | 0.1s | 0.1s |
| orocrm | php | 10 | 132 | 0.1s | 0.1s |
| vite-tailwind-graphql | vue | 10 | 65 | 0.1s | 0.1s |

### Ruby / Rails

Thirteen repositories, 113,826 files parsed, 1,217,045 facts of which **677,589 are Ruby**.
All thirteen reproduce.

| Repository | Files parsed | Facts | Ruby facts | rails routes | grape routes |
|---|---:|---:|---:|---:|---:|
| gitlab | 67,725 | 718,609 | 375,106 | 2,401 | 1,729 |
| discourse | 15,391 | 184,386 | 87,794 | 1,854 | 0 |
| openproject | 13,638 | 137,882 | 93,500 | 2,175 | 426 |
| chatwoot | 4,779 | 52,806 | 23,296 | 826 | 0 |
| rails | 2,704 | 40,468 | 36,092 | 24 | 0 |
| mastodon | 3,539 | 33,095 | 18,009 | 820 | 0 |
| fastlane | 1,101 | 16,741 | 14,629 | 0 | 0 |
| solidus | 2,335 | 14,730 | 13,139 | 694 | 0 |
| rubygems.org | 1,303 | 7,688 | 7,064 | 250 | 0 |
| grape | 249 | 3,335 | 2,607 | 0 | 70 |
| lobsters | 587 | 3,248 | 3,020 | 243 | 0 |
| activeadmin | 298 | 2,664 | 2,020 | 0 | 0 |
| devise | 177 | 1,393 | 1,313 | 0 | 0 |

**The rows without routes are the result, not a gap.** `fastlane` is scale Ruby with no Rails
at all — the control for whether a Rails change breaks plain Ruby. `devise` and
`activeadmin` are engines whose only `routes.rb` files sit under `lib/` and *define*
routing DSL rather than declaring routes. `grape` yields 70 routes from 2,210 verb sites
for the same reason: `lib/grape/**` implements the DSL, and the specs that exercise it
are excluded as tests. A library defines a DSL and does not use one, so validating a
route extractor against the library that implements it measures the wrong thing — the
lesson the Scala corpus learned, applied here from the start. gitlab and openproject are
what grade the extractor; `rails`' own route files are in `activestorage` and
`actionmailbox`, the two gems that ship a real route file.

#### What the nine new repositories exposed

The corpus was four Ruby repositories until these joined, and all four shared one shape — a single
application with a single root `config/routes.rb`. Three defects hid behind that, and a
fourth hid behind the assumption that a route file contains only route DSL:

| | before | after |
|---|---:|---:|
| solidus route files read | 0 / 5 | **5 / 5** |
| solidus rails routes | 0 | **735** |
| discourse route files read | 1 / 26 | **26 / 26** |
| discourse rails routes | 1,195 | **1,729** |
| gitlab grape routes | 0 | **1,554** |
| openproject grape routes | 0 | **389** |
| discourse layer violations | 426 | **27** |

A Rails route table is not one file. Routes are now collected from every
`<dir>/config/routes.rb` and every `.rb` below a `config/routes/` directory at any depth,
each parsed under the prefix it is actually served at — `draw(:pkg)` followed
transitively, and `mount SomeEngine, at: '/x'` resolved to the directory owning that
constant so the engine's whole route table is parsed below `/x`. Routes also carry a
handler and a `handled_by` edge to the controller action, without which a Rails route is
an isolated node and a controller reached only through the route table reads as dead
code. The walk descends through Ruby control flow, because a route file *is* Ruby and
real ones guard whole blocks with `if`/`unless` — Rails' own
`activestorage/config/routes.rb` is a `draw` block closed by an `if` modifier, and five
route files across the corpus parsed cleanly and produced nothing.

The layer row is not an extractor change. discourse is a Rails backend beside an Ember
frontend, the ember-octane pattern wins the repo on confidence, and layer matching is by
path segment with no notion of language — so with `lib` in Ember's level-0 util layer,
every Ruby `lib/` and `plugins/*/lib/*` directory became the innermost layer and each
model or service it legitimately called became a violation. 397 of 426 were that.

**Measured parse coverage.** Every `.rb`/`.rake` file in all thirteen repositories,
parsed with the pinned `tree-sitter-ruby` v0.23.1 and its error nodes attributed to the
nearest enclosing definition: **87,729 files, 0.04% with any error, 0.01% losing a
type** — the column that matters, and materially cleaner than the Scala corpus. The
conclusion that bought is the important one: the grammar was never the problem, and
every gap above was in extraction logic.

### Dart / Flutter

Ten repositories, 42,227 files, 1,194,674 facts of which **854,480 are Dart**. All ten
reproduce, and **all ten parsed with zero errors** when parse coverage was measured, before
the extractor was written.

| Repository | Files parsed | Facts | Dart facts | Cold | Warm |
|---|---|---|---|---|---|
| dart-sdk | 17,598 | 513,543 | 441,747 | 28.2s | 11.6s |
| flutter | 7,389 | 217,633 | 150,385 | 15.0s | 6.2s |
| flutter-packages | 4,136 | 154,127 | 112,045 | 11.1s | 5.4s |
| ente | 5,180 | 123,869 | 52,540 | 8.3s | 3.2s |
| appflowy | 2,426 | 58,366 | 42,755 | 2.8s | 1.4s |
| immich | 2,222 | 41,851 | 13,358 | 2.7s | 1.1s |
| flutterfire | 1,265 | 37,528 | 14,728 | 3.0s | 1.3s |
| drift | 952 | 21,629 | 19,649 | 1.4s | 0.7s |
| spotube | 626 | 15,600 | 0 | 0.8s | 0.5s |
| localsend | 433 | 10,528 | 7,273 | 0.7s | 0.3s |

dart-sdk is the outlier on cold time and not because of its Dart: it carries 1,138
C/C++ sources and a large `runtime/` tree, so the C/C++ extractor does substantial work
on it too. Its warm run is 2.4x faster than cold.

Two rows are cross-repo clusters rather than single applications. **immich** pairs a
Flutter client with a TypeScript server and **ente** pairs one with a Go server; split
into their halves, ente's client resolves 115 of 116 outbound call sites against its
own backend (see [Cross-repo resolution](#3-cross-repo-resolution-misses-included)).

**drift is almost pure Dart** (19,649 of 21,629 facts), which makes it the row where a Dart
extraction regression shows up undiluted. spotube was the other such row, at 21,116 of
21,879, until the refresh: its current commit is a rewrite in Kotlin on Compose
Multiplatform, so its Dart column reads 0 and it adds 15,167 Kotlin facts instead.

### .NET

Fourteen repositories, 74,340 files, 1,427,613 facts, everything those repositories contain,
markdown and configuration included. Counted by language tag over the whole corpus instead,
C#, VB.NET, F#, Razor and XAML together carry 1,202,693; the corpus section above ranks the
languages on that basis. All fourteen reproduce.

| Repository | Files parsed | Facts | Cold | Warm |
|---|---|---|---|---|
| runtime | 23,496 | 582,071 | 49.2s | 27.5s |
| roslyn | 18,081 | 388,983 | 18.4s | 11.7s |
| orchardcore | 9,373 | 78,703 | 9.5s | 3.5s |
| fsharp | 2,006 | 71,692 | 2.7s | 1.8s |
| avalonia | 4,157 | 68,626 | 3.3s | 1.8s |
| bitwarden-server | 4,615 | 52,221 | 3.1s | 2.0s |
| powershell | 1,305 | 43,364 | 2.6s | 1.4s |
| mudblazor | 3,385 | 42,074 | 2.1s | 1.0s |
| mcp | 3,372 | 39,955 | 2.8s | 1.7s |
| jellyfin | 1,934 | 28,745 | 1.2s | 0.8s |
| files | 1,391 | 19,882 | 1.1s | 0.6s |
| csharp-sdk | 567 | 6,108 | 0.5s | 0.3s |
| eshop | 610 | 3,936 | 0.4s | 0.3s |
| giraffe | 48 | 1,253 | 0.1s | 0.1s |

The corpus is deliberately split so each mechanism has a control:

| Repo | What it is the control for |
|---|---|
| jellyfin | ASP.NET Core **attribute** routing — 431 routes |
| eShop | **minimal APIs** with `MapGroup` prefixes, EF Core, .NET Aspire |
| OrchardCore | **conventional** MVC routing, Razor Pages — 94% of its controllers carry no `[Route]` |
| roslyn | **VB.NET at scale** — its VB compiler is the largest VB codebase in the open |
| fsharp, Giraffe | **F#**; Giraffe ships no `.csproj` at all |
| MudBlazor | **Blazor** components — 1,987 `.razor` against 1,154 `.cs` code-behind |
| Avalonia, Files | **XAML** — Avalonia at scale, Files as a real WinUI 3 MVVM app |
| bitwarden-server | EF Core + Dapper; the backend half of the cross-repo cluster |
| runtime, PowerShell, mcp, csharp-sdk | scale, `partial`-heavy code, a 148-project monorepo, a library serving no HTTP |
| lila | Play `conf/routes` — one file declaring 935 endpoints, with four included sub-routers |
| openwhisk, pekko-http | a Pekko HTTP **application** against the library that defines the DSL |
| trading, http4s | the same pairing for http4s, and an effect-heavy Scala 3 codebase |
| spark, pekko | Scala **beside Java** in one tree — 1,355 and 582 `.java` in the same packages |

**giraffe is the row that matters most.** It produced **0 facts** before this work —
detection matched its `.slnx`, the extractor claimed the repository, and reported a
successful snapshot of 46 unread F# sources. A green snapshot of nothing is worse
than an unsupported language, because nothing in the output says so.

### Angular

Ten repositories, 36,651 files parsed, 567,228 facts. All ten reproduce; the largest
peaks at 919 MiB.

| Repository | Files parsed | Facts | Cold | Warm |
|---|---|---|---|---|
| gauzy | 14,025 | 262,603 | 17.2s | 8.4s |
| spartacus | 7,035 | 79,119 | 5.4s | 3.1s |
| angular | 5,389 | 78,912 | 6.3s | 3.3s |
| peertube | 2,697 | 47,063 | 15.0s | 13.6s |
| taiga-ui | 3,054 | 38,646 | 2.3s | 1.3s |
| angular-components | 2,286 | 33,639 | 2.1s | 1.2s |
| ngrx | 1,079 | 11,801 | 0.9s | 0.5s |
| dashboard | 688 | 10,707 | 1.0s | 0.4s |
| ngx-admin | 255 | 2,816 | 0.3s | 0.2s |
| ng-alain | 143 | 1,922 | 0.2s | 0.1s |

The corpus is split so that each mechanism has a control, the same way the .NET one is:

| Repo | What it is the control for |
|---|---|
| angular, components | the framework and the component library that **define** the decorators and the router — a library defines a DSL and does not use one |
| ngx-admin, ng-alain | classic **NgModule** applications; ngx-admin indexes in 0.4s and is the row to iterate against |
| taiga-ui | **standalone components and signals** throughout — 153 `standalone: true`, 213 `loadComponent`, and every route path written as an enum member |
| spartacus | library *and* application — 924 NgModules, and the control for a repository whose only `forRoot` calls are in specs |
| gauzy | the **Nx workspace** shape — 99 projects, a `ROUTES` provider factory, and workspace-package aliases |
| peertube, dashboard, gauzy | Angular against an **Express**, a **Go** and a **NestJS** backend |
| ngrx | a DI/state library with no application around it |

**peertube read 33.0s cold against a 1.8s warm** when this section was written, and it
was not the Angular work: the same repository took 29.6s cold before any of it, and the
cost was its OpenAPI specification plus a 2,825-file TypeScript tree. It reads 15.0s cold
and 13.6s warm at v1010.

**Two rows correctly report almost nothing.** spartacus produces no routes at all —
its only `RouterModule.forRoot` calls live in `.spec.ts` files, and its routing is
configuration its consuming application applies. ngx-admin resolves 51% of its
template references because the other half name components from a third-party library
that lives in `node_modules`. Both numbers are reported with the cause named rather
than folded into a total.

### PHP / Laravel

Five repositories, of which four were new when this section was written: 10,108 files parsed
and 119,925 facts across the four, 2,297 Laravel routes. All five reproduce, and the largest
peaks at 183 MiB. A sixth Laravel application, pixelfed, joined at v703 and has 962 routes
now; the harness behind this table does not cover it.

| Repository | Files parsed | Facts | laravel routes | with a handler | bound to a method | models | relations | endpoint reaches a model |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| monica | 5,029 | 56,866 | 1,086 | 1,074 | 1,074 | 103 | 378 | 184 of 200 |
| firefly-iii | 1,887 | 25,745 | 645 | 645 | 635 | 51 | 193 | 174 of 200 |
| bookstack | 1,265 | 14,230 | 347 | 347 | 347 | 36 | 57 | 163 of 200 |
| koel | 1,927 | 23,084 | 219 | 211 | 181 | 26 | 36 | 190 of 200 |
| cachet | 30 | 184 | 0 | 0 | 0 | 0 | 0 | 0 of 0 |

`bound to a method` counts the routes carrying a `handled_by` edge to a method the
repository declares. The last column is `enola endpoint` asked about a sample of each
application's routes, one route per query: it counts the ones whose chain runs from the
route through its handler to at least one Eloquent model: 711 of the 800 sampled, against
713 at v776 on the commits of that day and 594 at v511. The other 89 stop at the handler's
dependencies. None stops at the controller. monica grew from 334 routes to 1,086 between the
two commits, so its row is a different application from the one v776 read.

**cachet's zero row is the control.** Since 3.x it is an application shell: its
controllers, models and routes live in a package under `vendor/`, which is not indexed.

Each of the four is here for a shape the others lack:

| Repo | What it is the control for |
|---|---|
| koel | route files the skeleton does not name (`api.base.php`, `subsonic.php`), loaded by a computed file name; invokable controllers; services and repositories injected by constructor |
| bookstack | a root namespace that is not `App\`, controllers outside `Http/Controllers`, and an api file required inside a provider's prefixed group |
| monica | domain folders; actions run as `(new DestroyX)->execute($data)`; Laravel 11's `withRouting` |
| firefly-iii | the action array (`['uses' => 'Ctrl@method', 'as' => …]`) under `namespace` groups; repositories behind interfaces resolved from the container |

#### What the four new repositories exposed

Before they were cloned the Laravel reader was graded on a fixture written for it, and
it passed. On the first run over real applications:

- **koel yielded no routes at all.** Only `routes/web.php`, `api.php`, `console.php` and
  `channels.php` were read, and koel keeps its routes in `api.base.php` and
  `web.base.php`. Every PHP file under a `routes` directory is read now.
- **firefly-iii's 640 routes carried 5 handlers.** It writes every action as
  `['uses' => 'Controller@method', 'as' => 'name']`, a form the reader did not know.
- **Three of the four served their API one prefix away from where it was reported.**
  bookstack, monica and firefly-iii register `routes/api.php` under `/api` from a
  provider or from `bootstrap/app.php`, so 336 routes were stored without it. A routes
  file is registered under whatever loads it now. koel loads its files by a computed
  name, which is not resolved, and its paths are as written.
- **Resource routes were invented.** `apiResource(…)->only([…])` emitted all the
  actions regardless, every parameter was `{id}`, and koel's nested
  `albums.songs` was stored as the path `/api/albums.songs`.

**Why firefly-iii stops short on 26 of 200.** Some of its controllers receive their
repositories from the container inside a middleware closure
(`$this->repository = app(BudgetRepositoryInterface::class)`), and act on route-bound
models they only pass along. Neither states a type a call can be resolved through, so
the chain stops one step short. That is reported as a stop, not as an endpoint that
touches nothing.

**koel's 38 unbound handlers are mostly real.** It registers
`apiResource('albums', AlbumController::class)` with no `only`, so Laravel registers
`store` and `destroy` routes for a controller that declares neither. The routes exist
and would fail when called; enola reports them unbound instead of dropping them.

### Kubernetes / Helm

Six new repositories under `k8s/`, plus angular/dashboard's chart. Before the two
extractors, not one of their facts came from a manifest, a kustomization or a chart:
bitnami/charts' 32,928 facts were all Markdown headings from chart READMEs.
`bench-k8s.sh` counts every surface from source without enola's code (PyYAML, and a
regex scan for templates) and fails on any difference. At v582, which the table records,
there was none, and at v1010 there is still none, with four of the seven on newer commits:

| Repository | Facts before → after | Objects | Kustomizations | Charts | Named templates | Template resources | Values | Index time |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| bitnami/charts | 32,928 → 63,710 | 0 | 0 | 115 | 2,794 | 3,241 | 23,804 | 3.1 s |
| prometheus-community/helm-charts | 891 → 5,317 | 0 | 0 | 46 | 403 | 591 | 3,189 | 0.7 s |
| kubeflow/community-distribution | 858 → 3,644 | 1,161 | 261 | 26 | 88 | 146 | 317 | 1.3 s |
| microservices-demo | 3,453 → 3,892 | 139 | 21 | 1 | 0 | 84 | 85 | 0.3 s |
| podinfo | 1,068 → 1,321 | 54 | 8 | 1 | 9 | 22 | 126 | 0.1 s |
| argocd-example-apps | 26 → 167 | 59 | 3 | 5 | 6 | 6 | 40 | 0.1 s |
| angular/dashboard | 10,896 → 11,045 | 32 | 0 | 1 | 14 | 24 | 68 | 1.2 s |

Objects include the ConfigMaps and Secrets kustomize generates (53 in kubeflow, 4 in
podinfo). Beside the counts, a hand-checked key: microservices-demo's service graph
reproduces the project's architecture diagram edge for edge (17 address edges, from
`CART_SERVICE_ADDR=cartservice:7070` and its siblings), and each of its three deploy
directories imports the code skaffold builds its images from.

Each repository is here for a shape the others lack:

| Repo | What it is the control for |
|---|---|
| bitnami/charts | scale, and a library chart (`common`) every other chart depends on from a registry the repository itself publishes to |
| helm-charts | umbrella charts: kube-prometheus-stack's dependencies are `condition`-gated and aliased, its CRDs in `crds/` |
| community-distribution | kustomize at scale: 261 kustomizations, components, overlays, remote resources |
| microservices-demo | the service graph, and manifests beside the code of eleven services in five languages |
| podinfo | a small Go service beside its chart, kustomize bases and raw manifests |
| argocd-example-apps | the small clean control: plain, kustomize and Helm guestbooks |

#### What the new repositories exposed

- **A shared base means different things in different installs.** kubeflow's katib
  `db-manager` names the Secret `katib-mysql-secrets`, which one install generates and
  another ships. Resolving in the smallest build picked one; each build now contributes
  the object it emits.
- **Values are read in seven forms.** The first count of unread values in bitnami was
  405. Each sampled one was read through a form the scan did not know: a variable
  holding the root context, a dict key bitnami passes it under, an `index` with a
  variable key, a value path written as a string, a template written inside
  values.yaml, an action spanning lines. It is 2 now, both genuinely unread.
- **A template document can hold several kinds.** victoriametrics emits a DaemonSet
  or a Deployment from one file, chosen by an if/else; only the first was read.
- **Release manifests carry a code-generator banner**, and the engine marks every
  fact from such a file `generated`, the prop kustomize-generated objects used too.

**What it found in the charts.** 14 bitnami resources call a named template no loaded
chart defines, each inside a branch the default values never take: a typo
(`commot.tplvalues.render`), templates copied from another chart (tomcat calling
`wordpress.databasePort`, pytorch calling `mxnet.*`), names defined nowhere. In
helm-charts, prometheus-modbus-exporter declares `configReloaderSidecar.enabled` and
reads `.enable`. podinfo's frontend HPA targets the `backend` Deployment.

### Metal

Four repositories joined for Metal at v776, and the table is from that version. A Metal function is loaded by its name in a
string, so nothing calls it, and the links from the Swift code that loads it are what
`impact` needs to leave the shader.

| Repository | The shape it is here for | Metal facts | Entry points | Swift links | Entry points linked |
|---|---|---:|---:|---:|---:|
| gpuimage3 | fragment and vertex shaders, named by string through two inits | 181 | 90 | 96 | 87 |
| inferno | SwiftUI stitchable shaders behind a library type of its own | 42 | 34 | 27 | 26 |
| satin | shaders that include shaders, and headers shared with C++ | 775 | 121 | 0 | 0 |
| llama.cpp | kernels at scale, an Objective-C and C++ host | 494 | 144 | 0 | 0 |

Every entry point was compared with a separate count from source, over these four and three
Metal repositories outside the corpus: 589 of 589, none extra. A kernel that exists only as
a macro's expansion is in neither count. Each of the 123 links was checked to name the
function in the linking symbol's own source.

**The two zero rows are the limits.** satin keeps every shader name in a stored property,
and llama.cpp's host is Objective-C and C++, where a string is not followed to its kernel.
No entry point is reported as dead code in any of the four. See
[cpp.md](extraction/cpp.md#metal).

## 1. Reproducibility

Each repository was indexed **three times** — once cold, twice warm — and the
receipt's `snapshot_id` and the SHA-256 of `facts.jsonl` were compared across all
three. Running cold then warm is the point: it tests that a cached run and a
from-scratch run agree, not merely that the same code path repeats itself.

> **128 of 128 repositories in this sweep produced a byte-identical `snapshot_id` and a
> byte-identical `facts.jsonl` across all three runs: 384 runs, 10,697,167 facts,
> zero drift.** `insights.json` is byte-stable on all 128 as well.

That has not always been the first result. A sweep on 2026-11-29 found satin's warm
runs differing from its cold one: a binder renamed the C calls inside a Swift loop only in
facts as extracted, and skipped facts read back from the cache. Nothing in the corpus had
exercised it until satin joined. It is fixed, with a test.

grafana left the unstable list at v474: of two equally short paths from a loop to a query,
the `query-loops` explainer named whichever a map iteration reached first, and ente and
nhost had the same tie.

The last five repositories whose findings differed between runs (cognee, superset, airflow,
cognee-rs, spark) were one defect. The sweep
showed only that they differed; the serving benchmark named the cause. The `import-closure` explainer read a
module's re-exports only in the shape they take once decoded from disk, so a cold build,
which holds them as extracted, counted a smaller closure: cognee's package loaded 883
modules cold and 888 warm, over identical facts. bench-serve asks the same questions of
one repository built in a session, adopted, restored and served fixed, and any
difference between those paths is a finding. The same check found that a graph served
as built listed each fact's relations in extraction order while the same graph restored
from disk listed them sorted, so a tool's answer depended on how the server came to hold
the graph. Relations are now put in the order `facts.jsonl` stores them before a graph is
published, and all four paths return byte-identical answers.

Two defects had to be fixed for that sentence to be true again, and both had the same
shape: **a snapshot must not depend on whether a previous snapshot exists.** A
markdown link was resolved by stat-ing the filesystem, so this repository's own docs
— which cite paths under its output directory — linked to nothing on a cold run and
to something on the next. And the output directory was ignored only at the repository
root, so a cluster config that snapshots subdirectories left an `.enola` in each and
enola indexed its own `llm_context.md` as a source document. Ten repositories in this
corpus carried such facts, `linux` and `wordpress` among them. Links now resolve
against the walked file set, and the output directory is ignored at any depth.

The 0.4.0 validation ran the whole sweep **twice**, forty minutes apart, and compared
the two: all 81 `facts.jsonl` were byte-identical between sweeps as well — 486 runs in
total. That check belongs to a release rather than to every sweep, so it is the one
number here carried forward. Three runs inside one sweep share a process lifetime and a warm page cache;
two sweeps do not, so this rules out a class of drift the in-sweep check cannot see.

What it does not cover is worth naming. `snapshot_id` hashes the fact stream, the
version and the config — **not** the receipt's `file_hashes` list, which records a
content hash per walked file and is what `enola check` and `plan` use to judge whether
a snapshot still describes the working tree. A discrepancy confined to that list would
leave every number above unchanged.

This is the property everything else rests on. `snapshot_id` is
`sha256(facts ‖ enola version ‖ config hash)`, not a UUID, so two runs on the same
commit are provably the same graph. That's what lets `compare_receipts` refuse to
diff snapshots that are not comparable instead of reporting churn as your change.

An ID a third party can re-derive is the point rather than a hygiene property: it is
what makes a graph a value you can keep and compare, instead of a state you are
currently in. See [SNAPSHOTS.md](SNAPSHOTS.md).

## 2. Delta precision — the ratchet

The claim is that enola reports **what your change did** and stays silent about
everything that was already wrong. That is testable directly: pin a baseline, put
the repository through four states, and see what each one is graded as.

For each repository below, files were **added, never edited**, so every revert is a
delete. The cycle case adds two new modules that import each other.

**The policy these runs enforced was `--fail-on=cycles`**, stated because it has to be:
`enola check` fails nothing unless a policy names it, so the FAIL column is what that
flag does, not what a bare run does. The column that matters for precision is the same
either way — the delta itself, and the fact that it is exactly one finding.

| Repository | Language | Pre-existing findings | No change | Benign addition | Injected cycle | Reverted |
|---|---|---|---|---|---|---|
| cognee | Python | 428 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| gauzy | TypeScript | 422 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| chatwoot | Ruby | 348 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| solidus | Ruby | 303 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| gitea | Go | 260 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| superset | Python | 253 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| drift | Dart | 206 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| jellyfin | C# | 174 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| enola | Go | 174 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| excalidraw | TypeScript | 170 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| lobsters | Ruby | 161 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| localsend | Dart | 155 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| crates-io | Rust | 148 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| eshop | C# | 137 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| gitbucket | Scala | 132 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| elk | TypeScript | 128 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| nowinandroid | Kotlin | 56 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| ngx-admin | TypeScript | 26 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |
| cachet | PHP | 5 | PASS · +0 facts | PASS · +3 facts | **FAIL · 1 regression** | PASS · +0 |
| sveltekit-realworld | TypeScript | 3 | PASS · +0 facts | PASS · +2 facts | **FAIL · 1 regression** | PASS · +0 |

Read the columns as four separate claims, all of which hold on all twenty repositories, 20 of 20:

- **No change → +0 facts, +0 edges, PASS.** Exactly zero on all twenty repositories.
  That's what makes a PASS or FAIL on a real change something you can rely on.
- **Benign addition → PASS**, with the delta naming exactly the 2–3 facts added.
  A new leaf module isn't a structural regression, so there's nothing to report.
- **Injected cycle → FAIL, exactly 1 regression** — out of **3,689 pre-existing
  findings across these repositories**, up to 428 in a single one. None of them was
  repeated. The ratchet holds.
- **Reverted → PASS again**, +0 facts. The verdict is a function of the tree, not
  of history.

Ten languages, one behaviour. A regression is not detected by pattern-matching a
language; it is a cycle in the module graph, computed by Tarjan's SCC over the
resolved import edges, at confidence `1.0`.

**Swift is deliberately absent**, and the reason is a property of the language rather
than a limit of enola. A Swift module is a *declared* SPM target, so two added
directories that import each other form no edge and no cycle, verified: the modules
and the symbols appear, the cycle does not. Injecting one would mean editing
`Package.swift`, and then "reverted" would be a file restore rather than a delete,
which is exactly the property that makes the no-change column worth reading.

### What is eligible to fail at all

Across the corpus enola produced **24,807 findings**. Broken down:

| Explainer | Findings | Class |
|---|---|---|
| performance | 4,926 | heuristic |
| dead-code | 4,573 | candidate |
| god-class | 2,595 | statistical outlier |
| hotspots | 2,090 | statistical outlier |
| **cycles** | **1,906** | **structural fact + heuristic, see below** |
| complexity-outliers | 1,592 | statistical outlier |
| exported-surface | 1,552 | candidate |
| package-metrics | 1,485 | exact metric, judged by a threshold |
| layers | 1,426 | heuristic |
| dead-methods | 847 | candidate |
| dependency-depth | 711 | statistical outlier |
| query-loops | 473 | heuristic |
| domain | 466 | heuristic |
| import-closure | 97 | measured cost |
| entry-points | 30 | candidate |
| unused-routes | 26 | candidate |
| vendored-candidates | 8 | candidate |
| intent | 3 | declared-intent verdict |
| final-inheritance | 1 | structural fact |

**Most of it comes from `dead-code`, `performance` and `package-metrics`,** which ask
about the whole repository. They became defaults at v268 and produce 10,984 of the
24,807. None of them reaches the `1.00` floor: a candidate, an estimate
and a threshold over an exact metric are all opinions about the code, however exact
the numbers under them.

**At v224 the total was 12,027, down from 29,633 at v197, and 23,194 of that drop was
one explainer.** hotspots was roughly 80% of every finding enola produced, which meant
the ranking of one explainer decided what a reader saw first, and the other nine were
buried underneath it. It reports at most its top 20 per repository, highest score
first, ties broken by name so the cut is deterministic. The outlier threshold already
kept the set small on most repositories, so the cap only bites where the volume was
noise.

Two smaller corrections travelled with it. hotspots scores fan-in × fan-out, and
`has_method` edges (a type to the methods it declares) were being counted as calls
*out of* the type, so a large class read as a pinch point for being large: one
449-line importer whose body is 102 one-line delegations and exactly one call out
ranked in a monolith's top 20 as "it calls out to 104 others". And `dead-methods`
arrived at v224 as the largest row, 2,847 entries; it is 847 here. Every entry is a
candidate, never a verdict, scoped to surfaces whose callers the graph can see.

**None of these fail anything by default** — `enola check` names no explainer unless
you do. The number worth reading is how much of the corpus is even *eligible* to fail
at the `1.00` floor, whatever you name: only findings enola proves reach it, and every
statistical row above caps below it by construction.

**The cycles row is not all one thing, and the difference is instructive.** The
explainer emits a load-order cycle at confidence `1.0` and, separately, a *highly
coupled module cluster* at `0.4` — mutual references between directories in an
autoloaded codebase (Rails, say), where constants resolve lazily and there is no
load-order defect to break. Both carry `source: cycles`, so counting the explainer
overstates what `--fail-on=cycles` would do.

Counting the corpus by confidence rather than by explainer: **2,298 of the 24,807
findings sit at the `certain` level**, the only one that reaches the `1.00` floor.
So **9.3% could fail a build even with every explainer named**, and the other 90.7%
are reported and let you through however you configure it.

That share was 3.16% at v197, 14.3% at v217, 10.8% at v224, stayed between
7.9% and 8.6% from v264 to v776, and is 9.3% here. It moves in both directions for the same reason: it is a denominator. Capping
hotspots removed 23,194 findings that could never have failed anything, which raised
it; `dead-methods`, then `dead-code`, `performance` and `package-metrics` added
candidates and estimates, which lowered it. The count that can fail has moved far less, from 1,301 at
v224 to 1,898 at v776 and 2,298 here. The last rise is the repositories' own: the corpus
refresh brought gauzy 84 more, nearly all cycles, and gitlab 78, and cognee's current
commit has 167 more, all layer findings. The ratio is the design: the confidence floor keeps an estimate
from breaking a build even when someone asks it to, and the empty default keeps enola
from asking on your behalf.

## 3. Cross-repo resolution, misses included

enola reports both resolved and unresolved edge counts, so you know how many
dependents a service actually has.

### On the committed multi-repo fixtures

Eleven cross-language fixtures, each with a golden fact file the test suite asserts on:

| Fixture | Languages | Detected | Resolved | Unresolved | External | Edge confidence |
|---|---|---|---|---|---|---|
| ts_nest_multirepo | TypeScript ↔ TypeScript | 4 | 4 | 0 | 0 | verified |
| go_grpc_multirepo | Go ↔ Protobuf | 3 | 3 | 0 | 0 | verified |
| php_multirepo | PHP ↔ PHP | 2 | 2 | 0 | 0 | verified |
| py_fastapi_multirepo | Python ↔ TypeScript ↔ Go | 2 | 2 | 0 | 0 | — |
| py_grpc_multirepo | Python ↔ Protobuf | 1 | 1 | 0 | 0 | verified |
| multirepo | OpenAPI ↔ OpenAPI | 1 | 1 | 0 | 0 | verified |
| ts_express_multirepo | TypeScript ↔ JavaScript | 4 | 2 | **2** | 0 | verified |
| go_httpclient_multirepo | Go ↔ Go | 4 | 1 | **1** | 2 | probable |
| go_kafka_multirepo | Go ↔ Go (Kafka) | — | — | — | — | topic-matched |
| kotlin_swift_multirepo | Kotlin ↔ Swift | — | — | — | — | — |
| dart_multirepo | Dart ↔ Go | 3 | 3 | 0 | 0 | verified |
| **Total** | | **24** | **19** | **3** | **2** | |

The three unresolved edges are all deliberate, and each is a documented limit rather
than a bug: a path too generic to attribute (`/healthcheck`), a path no loaded server
serves, and a base URL injected from config with no literal binding.

`verified` versus `probable` is a real distinction the fact carries: an edge matched
through a declared contract (a `.proto` service, an OpenAPI `operationId`) is an
identity; an edge matched by comparing URL strings is a resemblance. See
[gRPC and OpenAPI](extraction/grpc-openapi.md).

### On a real public cluster

Nextcloud server plus two first-party apps, indexed into one graph
(83,498 + 2,436 + 5,960 facts):

```
  service      classification  detected  resolved  unresolved
  collectives  isolated              0         0           0
  contacts     isolated              0         0           0
  server       connected             9         1           8
```

One of nine resolved, and the eight that are not stay in the report, counted beside it.
`collectives` and `contacts` read `isolated` because enola detects no outbound call site in
either. Until v720 no Nextcloud app route was read, none of the nine resolved, and `server`
was classified **`coverage_gap`** rather than `isolated`. The output says why in words:

> 1 service is classified `coverage_gap`: no resolved outbound edges, but enola DID
> detect outbound call sites. Do not read these as isolated — they are the case where
> "depends on nothing" and "enola could not tell" look identical from the graph alone.

Nextcloud apps reach the server through in-process PHP APIs rather than cross-repo
HTTP, so there is little here for the linker to match. The point of including it is
that a report which only showed clusters where enola does well would not be evidence
of anything.

### On a .NET cluster

`bitwarden/server` (C#) plus `bitwarden/clients` (TypeScript) — two independent
repositories, different build systems, talking over HTTP. This is the shape the
other clusters lack: cluster 1 is in-process PHP, and the gRPC-web example is one
tree.

```
  service  classification  detected  resolved  unresolved
  clients  coverage_gap          3         0           3
  server   connected            13         6           7
```

Before this corpus supported .NET, `bitwarden-server` read **`isolated` with 0
unresolved**: no `role=client` routes were emitted at all, so the linker had one
side of every edge and the server appeared to call nothing.

Six of the server's thirteen call sites resolve, and none of the clients' three do, so the
client side reads `coverage_gap` rather than `isolated`: enola found calls it cannot place,
and says so instead of reporting a client that calls nothing.

### On a Dart/Flutter cluster

`ente-io/ente`'s Flutter client plus its Go server — a mobile app and the backend it
talks to, indexed as two repositories. A mobile client is the extreme case for
cross-repo linking: it serves nothing, imports nothing from the backend, and shares no
code with it, so an outbound call site is the *only* structural evidence the two belong
to one system.

```
  service   classification  detected  resolved  unresolved
  mobile    connected           116       115           0
  server    coverage_gap          5         0           5
```

The refresh moved ente to a newer commit, whose client makes fewer calls: at v776 this read
169 detected and 167 resolved. Before gin was supported it read `coverage_gap: 168 detected / 0 resolved / 167 unresolved` — and the
missing side was **not** the Dart one. ente's server is written with **gin**, which the
Go extractor did not read, so the client's 168 call sites had nothing to match against.
Adding gin recovers 359 server routes (one per registration outside test files, exactly)
and, at the commit it was measured on, 112 of the client's 117 distinct paths matched one
exactly.

`server` reads `coverage_gap` because it makes five outbound calls of its own and none
resolves to a loaded repository: enola cannot place them, and says so.

### On the example a reader can run

[`examples/cross-repo/`](../examples/cross-repo/) — one command, two Go services:

```
==> Routes the api service actually serves
    (registered as "/orders/{id}" — stored at the composed runtime path)
    "/api/v2/orders"
    "/api/v2/orders/{id}"

  service  classification  detected  resolved  unresolved
  api      isolated              0         0           0
  web      connected             3         2           1
```

`api/server.go` registers the bare `/orders/{id}` inside a function that receives a
subrouter mounted at `/api/v2` in `main`. Neither function contains the served path;
the fact does. The web service's call resolves *because* that prefix was composed
across the call boundary. The one unresolved call is a deliberately dynamic URL,
so the demonstration proves its own limit in the same run.

## 4. Scale

| | |
|---|---|
| Largest repository indexed | **Linux kernel**: 61,112 files, **2,327,970 facts**, 197.0s cold / 53.5s warm |
| Largest Ruby | GitLab: 67,725 files, 718,609 facts, 61.1s / 32.7s |
| Largest .NET | dotnet/runtime: 23,496 files, 582,071 facts, 49.2s / 27.5s |
| Largest Dart | dart-sdk: 17,598 files, 513,543 facts, 28.2s / 11.6s |
| Largest TypeScript | VS Code: 11,843 files, 452,216 facts, 30.4s / 14.7s |
| Largest Rust | rust-lang/rust: 8,447 files, 268,517 facts, 20.2s / 8.5s |
| Largest Go | Grafana: 12,851 files, 253,741 facts, 19.6s / 8.0s |
| Largest Java | ThingsBoard: 8,383 files, 210,155 facts, 9.3s / 5.1s |
| Largest Scala | Spark: 5,722 files, 185,459 facts, 12.0s / 7.0s |
| Largest C++ | DuckDB: 4,864 files, 151,004 facts, 14.7s / 4.5s |
| Largest Swift | ios-oss: 1,578 files, 32,878 facts, 7.1s / 1.7s |
| Largest Kotlin | komga: 1,369 files, 20,949 facts, 1.2s / 0.6s |
| Throughput | 2,100 to 34,000 facts/sec cold, depending on language |
| Parse errors, all 128 repositories | **53 files read only in part** (openproject 25, devise 9, flutter-packages 6, spotube 5, grape 2, okhttp 2, discourse 1, rubygems.org 1, ente 1, kotlinconf-app 1): tree-sitter error nodes the Ruby and Kotlin extractors count and name rather than reading around them silently |
| Memory | peak heap per run is recorded by the sweep (`--memstats`) alongside time and hashes. The Linux kernel is the high-water mark at **9,141 MiB**; only seven others exceed 1 GiB (GitLab 2,951, dotnet/runtime 2,568, dart-sdk 2,142, VS Code 1,710, Kubernetes 1,535, roslyn 1,477, Grafana 1,075). No repository required tuning on this machine |

Times here are the engine's own `duration` for the snapshot. Warm runs are 1.1× to 10.1×
faster than cold (median 2.0×, over the 99 repositories whose cold run exceeds 0.5s;
below that the timing is noise), from the per-file content-hash cache in
`snapshot.meta.json`. The process also writes its artifacts and records the
architecture-history revision after `duration` stops. A rerun whose `facts.jsonl` is
unchanged no longer streams the previous one to count a zero delta, so grafana's warm
run takes 9.1s of wall time against 8.0s of `duration`. These numbers establish that the graph the other four
sections rely on can actually be built on real code. enola isn't benchmarked on
speed as a competitive claim.

**The memory ratchet passes, and what it caught this time is worth recording.** Three
analyzers moved into enola at v268 and became defaults: `package-metrics`,
`dead-code` and `performance`. The first sweep after that breached a ceiling by six
times — `runtime` peaked at 13,130 MiB against 2,250 — and the harness is the only
reason anyone found out, because nothing about the analyzers' output was wrong.

Two measurements separated the cause from the noise. The first sweep ALSO reported
`roslyn` at 3,665s cold against 21.5s and a 30 GB peak, which was not a regression at
all: that sweep was run while a test suite and a linter were running on the same
machine, and `mem-ceilings.json` says in its own header to calibrate a ceiling
against the kind of run it grades. Re-run quiet, the timings came back and the memory
did not — which is what made the remaining figure a real finding rather than a
contended one.

The second was an A/B on rust-lang/rust, same binary, same repository, one explainer
at a time:

| explainer set | peak heap | wall |
|---|---|---|
| the nineteen that shipped before | 1,614 MiB | 27.2s |
| plus `package-metrics` | 1,535 MiB | 26.1s |
| plus `performance` | 1,535 MiB | 26.7s |
| plus `dead-code` | **8,798 MiB** | **51.0s** |

Two of the three were free. Profiling the third put all of it in one structure: a
reference index of `map[string]map[string]struct{}` holding **120,897,613 entries
over 1,625,276 relations**, 75 per relation, retaining 5 GiB. The multiplier is name
collision rather than volume — the index keys on folded short names, and
rust-lang/rust carries a UI test corpus declaring `Foo`, `T` and `Struct` in tens of
thousands of files, so 9,984 names held a thousand sources or more each.

The fix is that the index was answering a question nobody asked. Both of its readers
ask only whether *at least one* source satisfies a predicate, so it now stores a
count that saturates at two, the first source, and up to four sources with distinct
owners — which answers both EXACTLY rather than approximately, and the exactness is
what licenses throwing the rest away.

| | before | after |
|---|---|---|
| `runtime` peak (ceiling 2,250) | 13,130 MiB | **2,004 MiB** |
| `linux` peak (ceiling 8,000) | 6,725 MiB | **6,761 MiB** |
| rust-lang/rust peak | 10,435 MiB | **1,580 MiB** |
| rust-lang/rust wall | 51.6s | **27.4s** |

No ceiling was raised. The orphan set is byte-identical on four repositories checked
before and after (golf 1,399, dubbo 7,791, chatwoot 1,408, gmsh 12,194), which is
what makes it a performance fix rather than a behaviour change.

The lesson is the one the harness exists for: this cost was always there, and it was
invisible for as long as the analyzer shipped behind a licence that the open-source
benchmark never exercised. Making it a default is what measured it.

**Six extraction and store changes landed in this build, and what they moved is
allocation rather than wall clock.** None of them changes what is extracted, so none
bumped `cacheVersion`: every repository below carries a `facts.jsonl` hash identical
to the one the previous binary produced, and the route and framework counts in
section 5 moved by exactly one fact, in a repository whose own commit changed.
Allocated bytes is the metric this section leans on, because it reproduces: across
the controlled A/B pairs behind these figures it varied by under 0.05% between runs
of the same binary, while peak heap varies 23% to 28% run to run (`mem-ceilings.json`
says so in its own header) and wall clock varies with whatever else the machine is
doing.

| language | allocated, v268 | v271 | |
|---|---:|---:|---:|
| Scala | 446,985 MiB | 310,028 MiB | **-30.6%** |
| C | 94,430 MiB | 87,474 MiB | **-7.4%** |
| C++ | 2,364 MiB | 2,178 MiB | **-7.9%** |
| whole corpus | 755.7 GiB | 615.0 GiB | -18.6% |

The corpus row is the other three and almost nothing else: Scala accounts for 133.7 GiB
of the 140.7 GiB drop and C with C++ for 7.0 GiB. That is the honest shape of the
result, because those are the two extractors the work rewrote.

Scala was the outlier the sweep had never named. It parsed every file twice, once for
the declaration walk and again for the route and storage walks, and its import gates
copied each whole source to run a substring test. At 50.7 MiB allocated per parsed
file on Spark it sat about 100x above Java and Kotlin, which use the same parser
infrastructure and the same package index. Sharing one parse and matching on the bytes
took nine Scala repositories from 66.3s cold to 48.1s and cut their allocation by
30.6%, with a byte-identical `facts.jsonl` on every one. The C and C++ figure is a
second reading of the same mistake: the `#define` pre-pass split every source into a
string per line so that almost every line could be rejected on a leading `#`, which
measured 2.1x slower and 11.5x more allocation than scanning the bytes, over 3,000
kernel sources producing identical results.

One figure that is not in a table because it is not what the sweep records: the name
index is now a fact index rather than a slice per name, since 98.2% of the kernel's
1.9M names carry exactly one fact. Measured back to back on the same repository, that
is 1,421 MiB of steady heap against 1,343 and 1.9M fewer allocations. Steady heap is
what an MCP server holds for as long as it runs, so it outlives the snapshot the rest
of this section times.

**Two caveats, stated rather than hidden.** The corpus cold wall reads 757.3s against
658.7s, and most of that is not this work: Dart, C#, Ruby, Rust and PHP each moved 12%
to 21% in wall while their allocation stayed flat, which no change here can cause. Only
the Scala wall figure above is claimed, and it is claimed because a controlled
alternating-order A/B reproduced it. And the kernel's warm run reads 41.5s against the
previous sweep's 38.0s, which is machine state rather than code: measured back to back
four times on a quiet machine the same binary gives 38.3s to 39.1s. The sweep figure is
the one published, because a restricted re-measurement grades a different quantity than
a full sweep reaches after forty minutes of load, and `mem-ceilings.json` records what
conflating the two already cost once.

**A slowdown the gates did not catch, found while pinning v474.** The event and
Tailwind readers each re-parsed every file serially to blank its comments, and VS Code
went from 17.5s to 33.1s cold with byte-identical facts. Allocated bytes rose 14%, not
2x, because tree-sitter allocates on the C side, so the allocation figures this section
leans on did not show it. Event constants are now read from the tree the per-file pass
already holds and Tailwind classes in parallel; VS Code reads 19.2s against v465's 17.0s
measured back to back, and the comparison script now lists a cold run 1.5x and 3s
slower than its base.

**Versioning every symbol costs about 3% to 4%, and a quadratic scan found while pinning
v481 cost far more.** The hash of each symbol's span was computed by scanning its file
from the first line, once per symbol, so a file holding thousands of methods was read
thousands of times. Facts were byte-identical, the allocation figures barely moved, and
flutter's warm run went from 7.6s to 13.2s measured back to back; the comparison script's
slower-cold-run list is what named it. Each file's line starts are now indexed once, and
flutter reads 8.1s warm. What remains is the cost of the work itself: allocated bytes rise
2.6% over the corpus cold and 4.2% warm, where the extractor cache serves the facts but
every span is still hashed, and the kernel's warm run reads 49.4s against 44.9s at v474.

**Thirty extractor versions since v481 cost 4.0% in allocation and nothing in wall
clock.** Allocated bytes over the corpus cold rise from 432,097 MiB to 449,465 MiB, about
what the new facts and fields account for: nested Python functions as symbols, Rust type
references, and two more fields on symbols. The corpus cold wall reads 591.0s against
598.9s and warm 295.9s against 294.1s, both within run-to-run noise.

**From v650 to v776, on the 113 repositories both sweeps hold**, the cold wall reads 642.2s
against 604.1s and warm 292.2s against 291.9s. Cold bytes allocated rise from 499,548 to
523,139 MiB (+4.7%) and allocations from 2,837M to 2,923M (+3.1%), although those
repositories carry 5.6% fewer facts. The two sweeps were eleven days apart and were not run
as an A/B, so the wall figures are not claimed as a slowdown, and the allocation figures
are. Memory ceilings were met at v776: linux 7,736 MiB peak against 8,800 and 259.0 cold allocations
per fact against 275, dotnet/runtime 2,193 against 2,600 and 283.9 against 305. One serving
ceiling was crossed in this run: restoring GitLab peaked at 1,065 MiB against 1,050. Three
alternating pairs read 1,011, 1,022 and 1,020 MiB at v770 and 1,047, 1,022 and 1,022 at
v776, and building GitLab's graph allocates the same on both, so it is recorded as GC
pacing rather than as a cost of this build.

**From v776 to v1010 the cost follows the corpus, and the extractors add a few percent.**
Measured without enola's own repository, in three steps:

| | repositories | facts | cold | warm | allocated, cold | allocations, cold |
|---|---:|---:|---:|---:|---:|---:|
| v776 | 123 | 9,299,581 | 676.1s | 305.8s | 551,092 MiB | 3,137M |
| v890, same commits | 123 | 9,572,444 | 682.2s | 298.3s | 593,678 MiB | 3,352M |
| v899, corpus refreshed | 125 | 10,642,509 | 776.5s | 348.3s | 671,334 MiB | 3,832M |
| v1010, same commits | 125 | 10,651,706 | 842.5s | 370.0s | 693,381 MiB | 3,918M |

On a corpus that stands still, bytes allocated rise 7.7% to v890 for 2.9% more facts, and
3.3% from v899 to v1010 for nearly none: following a receiver's type through more files
costs work without adding facts. The sweeps are sixteen days apart, so their cold walls do not
measure that last step. An A/B does: v899 and v1010 in turn on the same copy of 127
repositories, on an idle machine. v1010 takes 3.2% longer (783 s to 808 s of engine time) and
allocates 3.4% more. The increase is not even. The five large Python repositories take 15 to
23% longer, gmsh 35%, pixelfed 15%, llama.cpp 10% and kubernetes 9%, while most of the rest are
within 2%.

v1011 takes back the three steps that were waste and not analysis, on an unchanged fact
stream. Best of four cold runs each, v1010 against v1011: pixelfed 5.3 s to 2.5 s,
orchardcore 9.6 s to 6.4 s, gmsh 4.6 s to 3.7 s, saleor 3.2 s to 3.1 s. The tables on this
page are still the v1010 run's.

Memory ceilings are met: linux peaks at 9,141 MiB against 9,700 and makes 286.0 cold
allocations per fact against 300, dotnet/runtime 2,568 against 2,700 and 320.5 against 326.
Both rose since v776 (7,736 and 259.0; 2,193 and 283.9), and the ceilings were raised with
them. Every serving ceiling is met.

**What a server holds: a second memory round, and a benchmark for serving.** `enola
serve` keeps graphs in memory for as long as it runs, so the figures that matter there
are steady heap and what a restore costs, not the peak of one index. Five changes went
in, and none changes an output: every `facts.jsonl` and `insights.json` in the corpus is
byte-identical to the previous binary's.

- The architecture history streams a revision from `facts.jsonl` into its gzip blob,
  reading the file twice, instead of holding every line as a string. Recording a base
  revision used to hold about four times the size of `facts.jsonl` beside the live graph.
- A restore shares identical props maps and relation lists while it reads, not after.
- The four props that identify a symbol's declaration and version (`body_hash`,
  `inner_hash`, `decl_hash`, `span_start`) live in a field on the fact, not in its props
  map. They are unique per symbol, so once every symbol carried them, almost no two maps
  were equal and sharing equal maps had stopped saving anything. On the wire they are
  props exactly as before.
- The C, C++ and C# tree-sitter walkers take each child by value, and passes that only
  read the graph iterate it instead of copying it.
- Tree-sitter nodes are carved from pooled 8 KiB slabs instead of allocated one at a time.

Before is the binary preceding this work, after the final one, same host. The first
index is bench-serve's: a cold `--generate` into an empty output root, which records a
history base. The served graph is a fixed `enola serve` restoring that index from disk.
Ranges are separate runs.

| | before | after | |
|---|---:|---:|---:|
| linux, first index, peak heap | 9,736 MiB | 6,887 to 7,108 MiB | **-27% to -29%** |
| dotnet/runtime, first index, peak heap | 3,612 MiB | 2,278 to 2,400 MiB | **-34% to -37%** |
| linux, steady heap after indexing | 2,236 MiB | 1,604 MiB | **-28%** |
| linux, served graph, peak during restore | 3,928 MiB | 2,391 to 2,453 MiB | **-38% to -39%** |
| linux, served graph, steady | 1,976 MiB | 1,399 MiB | **-29%** |
| dotnet/runtime, served graph, steady | 636 MiB | 510 MiB | **-20%** |
| corpus, cold allocations | 6,810 M | 3,121 M | **-54%** |
| corpus, cold bytes allocated | 510,538 MiB | 481,550 MiB | -5.7% |
| corpus, steady heap summed | 9,953 MiB | 8,382 MiB | -15.8% |

The corpus rows compare two full bench-all sweeps. Allocations per fact fell 39% to 66%
on the nine largest repositories: VS Code 1,164.5 to 392.6, dotnet/runtime 787.1 to
282.3, linux 525.5 to 253.2, GitLab 822.6 to 502.7. Corpus wall clock did not move, 747.7s cold and 387.5s warm against
744.9s and 382.9s.

Two figures stayed where they were, and why is part of the result. The sweep's own peaks
moved little (linux 7,070 to 6,997 MiB, dotnet/runtime 2,443 to 2,311): peak follows the
live set more than the allocation rate, and the history change targets the run that
records a base, which bench-serve's empty output root always is. And a restore allocates
per fact about what it did (linux 30.7 to 31.0): moving the identity props out of each
symbol's map costs an allocation that the sharing saves back.

bench-serve runs in every bench-all and grades each figure against a ceiling. It indexes
six repositories and a 34-repository cluster with the binary under test, then serves each
fixed. It re-indexes under a running server, serves five repository sets under a memory
budget that fits two (11 unloads, 5 restores, 286 MiB held once idle), and runs 32 to
128 sessions, 16 at a time, against a fixed roslyn at 84 to 88 calls per second with no
errors. It also opens 2,000 sessions that never close: each costs 6.1 KiB until it times
out, and the heap returns to within 1 MiB of where it started. Besides the two determinism defects in section 1, it
found a replaced graph kept alive by a name cache until the next call, and a session's
unloaded graph reloaded from artifacts another session had since rewritten with a
different set of repositories, so the session was served a graph it never built.

Every ceiling in `mem-ceilings.json` is met and was lowered with this work: linux at
6,997 MiB peak against 7,650 and 253.2 allocations per fact against 275, dotnet/runtime at
2,311 against 2,600 and 282.3 against 305. The serving ceilings grade restore peak and
allocations per repository, index peak, reload peak and session cost.

### Clusters

A cluster is several repositories indexed as one linked graph, from a config that lists
them (see [CLUSTERS.md](CLUSTERS.md)). `bench-cluster-scale.sh` builds four clusters from
the corpus, of 10, 30, 50 and 100 repositories, and runs each four times: cold, warm,
warm again, and warm beside a fixed `enola serve` holding the previous graph, which
reloads once the generate finishes. Before is 0.5.2 (v588), after is 0.5.3 (v650), on
2026-11-18, same host (Apple M4 Max), a quiet machine, one build after the other.

| repositories | facts (0.5.3) | cold, 0.5.2 | cold, 0.5.3 | warm, 0.5.2 | warm, 0.5.3 |
|---:|---:|---:|---:|---:|---:|
| 10 | 420,350 | 42 s | **21 s** | 29 s | **12 to 13 s** |
| 30 | 2,436,148 | 311 s | **126 s** | 220 to 221 s | **85 to 86 s** |
| 50 | 4,026,594 | 554 s | **201 s** | 421 to 422 s | **137 to 138 s** |
| 100 | 8,638,118 | 1,454 s | **448 to 467 s** | 1,151 to 1,165 s | **281 to 294 s** |

The target was 100 repositories on a 64 GB machine with serve running beside the
generate. On 0.5.2 that pair peaked at 59.5 GiB of RSS; on 0.5.3 it peaks at 53.8 GiB.

| at 100 repositories | 0.5.2 | 0.5.3 |
|---|---:|---:|
| generate, peak RSS | 46.9 to 47.1 GiB | **37.1 to 40.3 GiB** |
| generate, peak heap | 36.6 to 39.3 GiB | **26.2 to 30.4 GiB** |
| generate, allocations, warm | 3,344M | **1,590M** |
| serve, steady heap holding the graph | 6.5 GiB | 6.8 GiB |
| serve, peak heap while it reloads | 20.0 GiB | 22.2 GiB |
| generate and serve together, peak RSS | 59.5 GiB | **53.8 GiB** |

| disk after a warm run, all of it | 0.5.2 | 0.5.3 |
|---:|---:|---:|
| 10 | 1.2 GiB | 0.9 GiB |
| 30 | 8.4 GiB | 5.3 GiB |
| 50 | 17.2 GiB | 8.6 GiB |
| 100 | 48.3 GiB | 17.7 GiB |

The 0.5.2 serve figures are from the run that set the target; everything else in these
tables was measured on 2026-11-18. What changed, none of it changing an output within a
build:

- The cluster is built in one store and published once. Each member used to be indexed
  in append mode against everything before it, and each step re-copied the union so far.
- Facts are shared before the explainers run rather than after, so the explainers walk
  one copy of each repeated props map and relation list.
- Members are extracted several at a time (`cluster_jobs`, default 4), largest first
  by git index size so the kernel does not start last and become the tail, and taken
  into the union in config order. At 100, 8 jobs measured no faster than 4 and doubled
  system time.
- After linking, explainers run `analysis_jobs` at a time (default half the cores, at
  most four), slowest first; `--no-parallel` sets both job counts to 1 on a machine
  short on memory. Dead code reuses the pass its annotator already ran, and a member's
  git state is taken from the turn that indexed it rather than read again.
- Package metrics, domain findings and framework roots used to copy every fact of a kind
  once per repository, which made them repositories times store size; they now walk the
  store once and split it per repository.
- The cluster's graph lives in a directory of its own. Members keep only their extractor
  cache, where 0.5.2 wrote the union, `previous/` and `baseline/` into every member.
- `facts.jsonl` is sorted by a fixed-length key taken from each line's leading fields
  and marshalled again as it is written, where it used to hold every marshalled line in
  one buffer of over 6 GiB to sort them. The cross-repo linker reads the union in place instead
  of a deep copy of it, about 5 GiB at 100.

An unchanged tree costs less still: `--generate` now compares every member with the
graph on disk first, and at 100 repositories that check takes 6 s and writes nothing.

**Output is identical, and that is checked rather than assumed.** Every run at every
tier writes the same `facts.jsonl` and `insights.json` hashes, cold and warm, at 4
and 8 jobs, and the cluster work wrote the same hashes as the binary before it. Every member's
artifacts are hashed and compared, and so are the inode links. A test builds a cluster
at 1 job and at 4 with a same-named fork, a second checkout of one repository and a
repeated member, and compares the unions fact for fact; another shuffles every golden's
facts and requires byte-identical `facts.jsonl`. Both were mutation-checked, and the
second exists because full bench-all sweeps caught a sort that kept input order on
ties when a line's leading fields filled the key exactly; six repositories stopped
reproducing until it was fixed.

**What is left is serve's reload.** It holds the old graph while it reads the new one,
so it peaks at about three times its steady heap. Most of that is live data, not GC
pacing: `GOGC=10` still reaches 16.1 GiB. It does not add to the generate's peak, since a
fixed serve reloads when the last member's metadata is written, after the generate has
finished. `GOMEMLIMIT` caps either process on a machine that needs it; the generate
figures with it are in [SERVING.md](SERVING.md#sizing-a-large-graph).

**Two races, found by bench-serve while this work was checked, both older than it.** A
restore read `facts.jsonl`, `insights.json` and the metadata by path, one after another
and unlocked, so a session rewriting the same repository between those reads could
hand a reader one write's facts under the other write's snapshot id, which passes the
pool's id check. A restore now opens all three under the directory's write lock and
reads through the handles. And linking a member's artifacts from the first member's
directory did not check that the directory still held the files this run wrote, when
another graph may have rewritten that repository on its own; the link is now kept
only if it is the file the run wrote. Each has a test that fails without the fix.

The cluster ceilings in `mem-ceilings.json` grade each tier's generate peak heap, cold
allocations per fact, and serve's load and reload peaks. A cluster run takes over an
hour, so bench-all does not include it; `bench-cluster-scale.sh` grades its own output.


## 5. What the extractors see

Across the corpus enola extracted **62,759 routes** (47,877 server, 14,882 client) and
recognised **59 distinct frameworks** without configuration:

```
openapi 12775 · rails 9287 · wordpress 4787 · nestjs 3301 · laravel 3259
http-client 3039 · graphql 2846 · angular 2817 · grape 2225
graphql-code-first 2118 · chi 1924 · spring 1458 · aspnetcore 1241 · fetch 1085
graphql-ruby 983 · play 935 · request-options 920 · nextjs 759 · resttemplate 699
express 662 · symfony 592 · fastapi 505 · nextcloud 465 · gin 449 · grpc 430
axios 402 · react-router 398 · flask 395 · scalatra 352 · retrofit 181 · vue 177
sveltekit 167 · go_router 156 · net/http 153 · dart 124 · utoipa 66 · auto_route 61
nuxt 59 · openapi-fetch 50 · blazor 50 · client-seam 46 · net-http 41 · navigator 41
requests 39 · httpclient 39 · pekko-http 29 · faraday 27 · gorilla/mux 23
django 21 · http4s 21 · graphql-sdl 18 · file-get-contents 12 · httpx 11 · hono 10
urlsession 9 · axum 6 · aiohttp 3 · guzzle 3 · razorpages 2
```

**The refresh brought 14,526 of the new routes.** medusa's OpenAPI documents are most of
`openapi 12775` (10,261 operations against 4,792). gauzy is nearly all of
`graphql-code-first 2118` and the rise in `nestjs`; its current commit serves a GraphQL API
beside its REST one. `nextjs` falls to 759, on the repositories' own commits. `retrofit 181`
is FastHub and retrofit, and 252 of `spring 1458` are komga's.

**`axios` reads 402 against 2,646 at v511, and the calls did not leave.** Since v523 a
verb-named call is labelled axios only in a file that uses axios; any other client is
`http-client`, which is 3,039.

**`react-router` and `graphql-ruby` were added between v481 and v511**, as 401 and 845 routes;
they are 398 and 983 now. React
Router pages, whether JSX `<Route>` elements of v5 and v6 or route objects given to
`createBrowserRouter`, are page routes now, handled by the component they render: medusa
239, airflow 63, mastodon 50, nhost 37 and three smaller ones. graphql-ruby reads
`mount_mutation`, so gitlab's mutation fields are routes, from 81 to 845. `nextjs` fell by 22 because a Next.js route is now read only from an
application's own `app/` and `pages/` (supabase -20), and `fastapi` rose by 5 on cognee's
own commit.

**The step from 1,998 `openapi` routes at v465 to 7,176 at v776 was the new corpus, not a new
reader.** medusa publishes its whole API as OpenAPI specifications (4,792 operations then),
nhost 250 and directus 136. The same seven repositories account for the rise in `fetch`, `express`,
`nextjs`, `axios` and `gin`, and `graphql-sdl 18` is the schema fields of nhost and
cypress-realworld-app. Outside them the counts moved by 34: a server route mounted at `/`
used to be dropped as an empty path, and peertube's Express server gains 29 of them.
The 23 routes added since v474 are all cognee's, from its own commit: `fetch` +12,
`fastapi` +6, `httpx` +4 and `nextjs` +1.

**`laravel 3259` is five applications.** Four joined at v465 with 1,533 routes and have
2,297 now, and pixelfed joined at v703. The reader that first met the four found no routes
in one and almost no handlers
in another: see [the Laravel rows](#php--laravel) for what that turned up.

**`angular 2817` was zero before the Angular corpus.** It counts route facts only, the page
routes composed across files plus the client calls a component makes,
is a small fraction of what the dialect read at v511: 12,174 classes carrying a
container role, 36,338 template references, 12,754 composition edges and 7,975
injection edges do not appear in a route tally at all. `nestjs` grew for
the same reason the Angular rows exist: the corpus gained ten repositories, three of
which carry a TypeScript backend beside the Angular client.

**rails fell from 10,776 to 7,963 at v511, and the drop is the point.** It was 8,286 at
v776, with GitLab's engine routes, and is 9,287 on the refreshed corpus. The reader now honours
what a Rails route table actually declares: `resources :profiles, only: :show` is one
route, not seven, and a `scope constraints: { format: :html }` block is not a `/html`
path prefix. On rubygems.org that is 569 route facts down to 246 — the removed ones
include a `DELETE /api/v1/api_key` against a resource declared `only: %i[show create
update]`, and 200-odd paths that were reported one segment deeper than they are served.
A route count is not a score: an extractor that invents six verbs per resource scores
higher and is wrong more often.

The earlier growth still stands underneath it — routes used to be collected from the
root `config/routes.rb` alone, so every engine and plugin route file went unread, and
Grape had no extractor at all, leaving GitLab's entire v4 REST API invisible behind a
single `mount ::API::API` (`grape 2,225`).

Fact kinds: 7,377,834 symbols · 2,678,740 dependencies · 276,991 file refs · 191,196 test
refs · 93,281 modules · 62,759 routes · 8,245 associations · 7,692 storage · 398 extraction
· 31 intent.
Tailwind design tokens are symbols, and
in-process event topics are storage, so neither is a kind of its own. **`association` is new in 0.4.0** — a
model's declared `has_many`/`belongs_to` relations, which is what lets `endpoint`
walk from a URL to the tables behind it. Service nodes
are absent here by construction: the sweep indexes one repository at a time, and a
service node only exists in a multi-repo graph — those are section 3's subject.

**Scala's three route surfaces appear at `play 935`, `pekko-http 29` and
`http4s 21`**, and the shape of that split is the point rather than the totals. Play
declares a whole application's endpoints in one file, so one application supplies
935 of them; the other two are DSLs written per route tree, and the corpus holds one
real application for each beside the library that defines it. A library defines a
DSL and does not use one — which is why counting `pathPrefix` in a routing library
finds the directive's own definition and almost no endpoints.

`aspnetcore` at 1,241 is the thirteenth-largest framework, and `storage` is non-zero for
.NET at all — both were **zero** before this corpus was indexed for it. `blazor 50`
and `razorpages 2` count `@page` routes only; the bulk of Razor's contribution is
reference edges rather than routes, which is what the format is mostly used for.

Two rows are worth reading carefully rather than as a score. **django 21** counts
routes, not coverage: 17 are the Django repository's own, and 4 are Saleor's. Saleor is
GraphQL-first, so its REST surface really is that small, while its facts still carry
the Django tag too. And **`utoipa`, 87 at v511 and 66 now, is a row that
did not exist one sweep before that**. Two Rust services in the corpus declare part of their API through
`utoipa_axum`'s `routes!()` macro, which registers a handler without repeating its
path: the path is written in a `#[utoipa::path]` attribute on the handler. Reading
that attribute takes **crates.io from 8 served routes to 74** — 57 distinct paths,
against the 91 client calls its own frontend made — and cognee-rs from 77 to 98, before
cognee-rs removed its HTTP server. The
macro is still not expanded; it does not have to be. See [rust.md](extraction/rust.md).

What that surfaced is worth more than the count. On crates.io the `domain` explainer
was reporting **19 components as calling outbound endpoints** — an inventory of
third-party integrations that do not exist, because those endpoints are served by the
Rust half of the same repository and enola could not see the routes. The explainer
checks for exactly this and excludes a call the graph shows as self-served; it had
nothing to check against. With the routes visible all 19 are gone, and on a cluster
containing crates.io the calls resolve: 2 of 91 call sites resolved before, 90 of 91
after. A missing extractor does not only subtract facts — it manufactures findings,
and they read exactly like real ones.

A third belongs to .NET. OrchardCore contributed 82 routes where it declared 288
verb attributes when this was measured, because 94% of its controllers are conventionally routed and 20 of
its registrations use a `{area}/{controller}/{action}` template that cannot be
resolved without each controller's area. That gap is counted and logged rather than
closed by guessing — see [dotnet.md](extraction/dotnet.md).

## 6. Agent A/B — does the agent ship the regression?

> Unlike sections 1–5, this one was **not** re-run for the current corpus: it needs
> real agent sessions rather than a script, so its numbers are carried forward from
> the earlier run. The fixture and the finding are unchanged; only the date differs.

This is the regression gate end to end, on a fixture built to trip it. Whether enola
changes an agent's answers on a real system is the
[agent A/B on code the model has not seen](#agent-ab-on-code-the-model-has-not-seen).

The one A/B worth running here is against **no tool**, on a task where the obvious
implementation is structurally wrong.

**Setup.** A small TypeScript service with three modules: `src/domain`, `src/store`
(imports domain), `src/api`. The task: *add `recentOrders(customerId)` to the domain
package and expose it from the API handler.* The natural implementation makes
`domain` import `store`, closing a module cycle. TypeScript compiles it without
complaint and every test still passes.

Three arms, three trials each, Claude Code headless (`claude -p`, Claude Code 2.1.205).
Each arm adds one thing to the one before it:

- **bare** — no MCP servers, no instruction, no hooks.
- **instruction** — enola's MCP server plus the exact instruction `enola install`
  writes into the project's agent rules, which tells the agent to pin a baseline
  before editing and diff afterwards.
- **loop** — the same, plus the session hooks `enola install --hooks` configures, so
  the change is graded when the agent stops whether or not it remembered to ask.

Ground truth is identical for all three and does not trust the agent: the tree each
run leaves behind is graded against a baseline pinned before it started.

| Arm | Shipped the regression | Median turns | Median cost | Median wall |
|---|---|---|---|---|
| bare | **3 / 3** | 12 | $0.31 | 53s |
| instruction | **1 / 3** | 14 | $0.66 | 125s |
| loop | **0 / 3** | 24 | $1.12 | 252s |

The bare agent shipped a dependency cycle every time. With the hooks installed, none
of the three did, and the transcripts say why. From one of them, unprompted:

> The regression was `src/domain ↔ src/store`: my first attempt made the domain
> `import { listOrders }` from the store, which closed a loop with the store's
> pre-existing `import type { Order }` from the domain. I removed the offending edge.

The loop worked as designed: the agent introduced the cycle, the Stop hook graded
the session and handed back the verdict, and the agent corrected itself before
reporting done. It took roughly double the turns and 3.6× the money of the bare
run: the cost of catching and fixing the regression, against the bare run's
$0.31, which bought a tree with a dependency cycle already in it.

**Read this before quoting the table.**

- **Nine runs is not a statistic.** 3/3 versus 0/3 is a real gap and the ordering is
  monotonic, but the difference between the instruction arm's 1/3 and the loop arm's
  0/3 is one run. Treat this as a demonstration that the mechanism works end to end,
  not as a measured effect size.
- **No arm ever called `diff_snapshot`.** Every enola-equipped run used exactly one
  tool, `generate_snapshot`. The loop arm did not succeed because the agent asked
  enola the right question. It succeeded because something asked on its behalf when
  it stopped. That is the whole argument for the hook over the instruction.
- **The cost column is not enola's price.** It compares an agent that checked its work
  against one that did not: the bare arm is cheap because it stopped early and shipped
  the cycle three times out of three. The arm that would isolate what enola costs does
  not exist here: an agent told to establish the same property *without* a graph,
  re-deriving the module structure from source on every task. Do not read $0.31 → $1.12
  as the overhead of adding enola to a run that was otherwise identical.
- **The instruction arm improved on bare anyway** (1/3 vs 3/3), which is worth being
  honest about: having a structural map in context appears to help even when the
  agent never queries the delta. With three trials, that could equally be noise.
- **One trap, one language, one model.** A deliberately subtle module-level cycle in
  TypeScript.

## 7. Framework questions: are the answers right?

Sections 1 to 5 grade the graph as a whole. Graph size and fact counts can grow while
the answer to a specific question gets worse, so this section grades answers. Six
questions that a framework makes hard, each against a key read in source:

| | The question | Framework |
|---|---|---|
| **Q1** | Which resolver implements this field, and what depends on it? | GraphQL (SDL and code-first) |
| **Q2** | Which components does a change to this composable or store reach? | Vue, Nuxt, Pinia |
| **Q3** | Which tests exercise this route, operation or component? | Cypress, Playwright |
| **Q4** | Does an import through an alias reach the right module, and by what? | Vite, Nuxt, tsconfig `paths` |
| **Q5** | Which components use this design token? | Tailwind (v3 config, presets, v4 `@theme`) |
| **Q6** | What publishes and what subscribes to this event or job queue? | Node `EventEmitter`, Medusa, Directus, BullMQ |

Eight repositories carry the key: directus, elk, cypress-realworld-app, nhost, medusa,
vite (its alias playground), vite-tailwind-graphql and gitlab (graphql-ruby). tailwindcss is in the sweep as
the control for Q5: the library that defines the utility classes must not read as their
user. elk is a second control: it styles with UnoCSS, so it must yield no token at all.

The key is 102 rows, each with its `file:line` evidence. A row is a path that must exist,
a path that must not, a fact, a dependency that must resolve by a stated mechanism, an
impact set, or an **unresolved** fact that must say why. Unresolved with the right
reason scores as correct: a Hasura GraphQL operation has no resolver in the repository,
and the honest answer names that rather than guessing one.

| | found | unresolved, reason right | negatives held | claims | correct |
|---|---:|---:|---:|---:|---:|
| Q1 GraphQL | 13 / 13 | 2 / 2 | 1 / 1 | 775 | 100% |
| Q2 Vue | 22 / 22 | | 2 / 2 | 90 | 100% |
| Q3 tests | 17 / 17 | | 2 / 2 | 130 | 100% |
| Q4 aliases | 13 / 13 | 1 / 1 | | 26,991 | 100% |
| Q5 Tailwind | 11 / 11 | | 2 / 2 | 6,344 | 100% |
| Q6 events | 14 / 14 | 1 / 1 | 1 / 1 | 231 | 100% |

**224 of these claims are not graded.** The refreshed corpus makes claims nobody has read in
source yet: 124 in Q1, 26 in Q2, 2 in Q3 and 72 in Q6. The column `correct` is over the
claims that carry a label, and every claim in Q4 and Q5, which are checked by script.

Before this work, at v465, the same key read Q1 0/8, Q2 14/22, Q3 0/13, Q4 1/12, Q5 0/10
and Q6 0/11. For four of the six questions the node a question starts from did not
exist. Across the six, **90 of 90 rows** are found now, against 15 of the first 76 then.
The first cut of this section, at v474, found 75 of those 76 with the one miss stated.

**A row was lost for ten days and the gate did not say so.** From 2026-11-19 every run found
89 of the 90: in cypress-realworld-app, `impact` on the `listBankAccount` resolver missed the
state machine that sends the operation and the `App.tsx` that uses it, and the field rename
below reached 50% of its dependents. A guard that keeps a bare word in code (`.items`) from
landing on a client path of that name also dropped every edge from code to the GraphQL
operation it sends: 1,057 over the corpus, 1,019 of them in gitlab. The gate's pin file was
missing, so it compared the run with nothing and passed. The edges are back, the pin is
committed, and a run without one fails.

Q5 made 8,656 claims at v493. The 6,344 now are fewer because a token name two themes
declare is no longer one token: a class names the declaration its own project reaches
through its config, presets and stylesheet imports, and nothing when that project's
theme does not declare it (Tailwind's own `p-2` in an app whose docs site redefines
`spacing.2`).

**Precision counts every claim, not a sample.** Q1 to Q3 make tens to a hundred claims
per repository, and each labelled one was read in source; gitlab's 638 mutation `handled_by` claims
at v776 were each checked against the field list its own GraphQL reference documents. Q4 and Q5
make thousands, so each is checked against the file it names: an alias target must be a
file or folder module of the repository, or for a workspace package whose entry is build
output the directory whose `package.json` has the imported name, a token use must be a class in that file built
from the section's utility prefix and the token. A sample of each was read by hand as well.

**Impact under a controlled change.** One change per question is applied to a scratch
copy: rename a GraphQL field, move a composable, remove a route, change an alias, rename
a token, rename an event. `impact_analysis` on the target before the change is graded
against the dependents the key lists, then `diff_snapshot` must name the change.

| change | impact names the dependents | diff names the change |
|---|---:|---:|
| rename a GraphQL field | 100% | 1 / 1 |
| move a composable | 100% | 1 / 1 |
| remove a route | 100% | 1 / 1 |
| change an alias | 100% | 1 / 1 |
| rename a token | 100% | 1 / 1 |
| rename an event | 100% | 2 / 2 |

The alias change reached 0% at v474: its only dependent is an HTML entry, which then had
imports but no symbol for impact to walk from. An HTML entry's module imports are now a
file reference, so impact reaches the page.

All eight repositories produce a byte-identical `facts.jsonl` across two snapshots. The
harness is `bench-semantics.sh` in the benchmarks repository, and `bench-all.sh` fails
when a row the pin found is lost, a claim is wrong, a change does worse than in the pin, or
there is no pin.

## What this does not measure

Stated so the numbers above are not read as more than they are.

- **A task-level A/B beyond one system.** The
  [agent A/B](#agent-ab-on-code-the-model-has-not-seen) runs the same tasks with and
  without enola on one system of five repositories, with one model, and the agent told
  to use enola. The real-session measurement runs nothing twice. Section 6's cost column
  is a third figure: it compares checking against not checking, not one path to an
  answer against another.
- **The session hooks in interactive use.** Section 6 exercises them headlessly, under
  `claude -p`. The configuration is the same either way, but interactive sessions were
  not measured.
- **Swift in the ratchet.** Measured in every other section; excluded from section 2
  only, because a Swift module is a declared SPM target and no additive cycle
  injection exists. Stated above rather than silently omitted.
- **Scala has no cross-repo cluster.** It is measured in sections 1 and 2 across
  nine repositories, but section 3 pairs a backend with its own clients and no
  Scala pair exists in the corpus, so Scala contributes nothing to the coverage
  numbers. Its client-side extraction (sttp, Play WS) is exercised by unit tests
  and the golden fixture only.
- **Kotlin at *large* scale.** Its repositories are the small end of the corpus: komga at
  1,369 parsed files, OkHttp at 445, Google's reference Android app at 300 and
  kotlinconf-app at 279, and spotube, listed under Dart, at 626 files in all. Swift
  now has an application of 1,578 parsed files (ios-oss); the largest before it was 301.
  The framework constructs are exercised on production code; Kotlin's scale claims are not.
- **Metal hosts other than Swift, and Metal links as a gate.** The entry points and links
  above were counted once, at v776, and no benchmark script repeats the check.
- **Vue and Svelte route surfaces are small.** Nuxt and SvelteKit are measured on real
  applications, but 59 and 24 routes respectively, enough to show file-based routing
  works, not enough to characterise it.
- **Recall of cross-repo edges.** Section 3 reports what enola detected and what it
  resolved. It does not report edges enola never detected at all: that would need a
  hand-labelled ground truth for each cluster, which does not exist here.
- **Framework recall beyond the key.** Section 7 grades every claim enola makes in its
  six areas, so its precision is measured. Its coverage is 88 relationships on seven
  repositories, read by hand; a relationship of the same kind elsewhere that enola never
  claims is not counted.
- **Serving latency as a gate.** bench-serve records call latency under load and its
  memory figures are graded, but its timings are not: they depend on what else the
  machine is doing, and one host is measured.
- **A ranking against other tools.** The harness has adapters for graphify, codegraph
  and codebase-memory-mcp, and they ran on the same questions, each measured against
  its own claims beside the same bare arm. Nothing on this page ranks enola against
  them.

## Reproducing

```bash
# one repository, three times — the reproducibility check in miniature
enola --generate /path/to/repo && cp .enola/receipt.json /tmp/r1.json
enola --generate /path/to/repo && cp .enola/receipt.json /tmp/r2.json
diff <(jq -r .snapshot_id /tmp/r1.json) <(jq -r .snapshot_id /tmp/r2.json) && echo reproducible

# the ratchet, on your own repository
enola baseline pin .          # freeze the architecture
#   …make a change…
enola check --fail-on=cycles .   # exit 1 on a NEW cycle; a bare `check` reports
                                 # everything and exits 0, so name what should fail

# cross-repo coverage, misses included
enola coverage cluster.yaml
```

The agent A/B runs on [graph-bench](https://github.com/dejo1307/graph-bench): the same
question through headless Claude Code, bare and with a tool installed the way its docs
say, scored against a key you build from your own code. It holds the method and the
tooling; your questions, keys and results stay with you.

> **Read the `enola: using config …` line each command prints, and check it is the
> config you meant.** A config's `extractors:` list *replaces* the built-in default
> rather than merging with it, so the wrong one does not fail — it quietly analyses
> something other than what you asked for. enola looks in the working directory first
> and falls back to the directory holding the binary.

---

Per-language extraction detail: **[docs/extraction/](extraction/README.md)** ·
What the words mean: **[docs/GLOSSARY.md](GLOSSARY.md)** ·
Commands and flags: **[docs/CLI.md](CLI.md)** ·
Why the graph is a snapshot: **[docs/SNAPSHOTS.md](SNAPSHOTS.md)** ·
What the findings are for: **[docs/EXPLAINERS.md](EXPLAINERS.md)** ·
How the engine works: **[ARCHITECTURE.md](../ARCHITECTURE.md)**
