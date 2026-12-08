// enola for opencode. Written by `enola install --hooks`; removed by `enola uninstall`.
//
// opencode has no hook configuration in the shape enola writes for Claude Code and
// Codex, so the same job is done from a plugin. What it does is also narrower than
// those hooks, and answers a different question: not "what did this session change",
// but "did this session start by reading the map, or by grepping for it".
//
// That distinction is worth a plugin because it is where the time goes. An agent
// opening an unfamiliar repository reaches for grep and glob first, and each of those
// is a round trip plus the files it decides to read afterwards. On a local model that
// is the difference between one answer and forty minutes of file reading. enola
// answers the same structural question from an index, once.
//
// Three mechanisms, weakest first, because the weak ones cost nothing and only the
// strong one can be wrong:
//
//   1. Tool descriptions: grep, glob and list carry one extra line naming the enola
//      tool that answers the structural version of their question. Models choose
//      tools by reading descriptions, so this is the cheapest intervention there is.
//   2. The system prompt: the same instruction, where it also reaches subagents. A
//      subagent never reads the project instruction file, and a subagent is exactly
//      where the blind searching happens.
//   3. The gate: the first searches of a session fail with a message naming the enola
//      tool to call instead. This one genuinely blocks, so it is bounded twice over: it
//      gives up after GATE_BUDGET refusals, and it gives up the moment any enola tool is
//      called, including one that failed. An agent that cannot get an answer out of
//      enola must always be able to fall back.
//
// TWO PLUGIN APIS. opencode 1.x and 2.x load plugins differently, and one file serves
// both. 1.x (from 1.4) reads a default export object with `id` and `server()`; 2.x
// requires `id` and `setup()` and ignores `server`, so the object carries both. The
// older 1.x form, a bare function as the default export, is rejected by 2.x outright:
// the plugin failed to load there and every mechanism above was silently off.
//
// CODE MODE. opencode 2.x puts MCP tools behind Code Mode by default: no tool named
// `enola_explore` exists, only one `execute` tool that runs JavaScript calling
// `tools.enola.explore(...)`, with the enola namespace listed as "24 tools, none
// shown". Every instruction enola writes names tools directly, and a model told to
// call `enola_explore` that cannot find it concludes enola is not installed, which is
// what local models were observed doing. So under 2.x this plugin turns Code Mode off
// for enola's servers, and only where the user has not set `codemode` themselves. It
// does that at runtime rather than in opencode.json because older 1.x validates
// MCP entries strictly (1.4.7 does, 1.14.17 no longer does) and would refuse to start on
// an unknown `codemode` key.

// Searching tools. `read` is deliberately absent: reading a file you have already
// located is not the thing enola replaces, and blocking it breaks every session.
// `list` exists only in 1.x; naming a tool that is not there costs nothing.
const SEARCH_TOOLS = new Set(["grep", "glob", "list"])

// How many searches one session may have refused before the gate gives up. Two is
// enough to change the opening move, and small enough that a session where enola
// turns out to be unhelpful loses seconds rather than minutes.
const GATE_BUDGET = 2

// What to reach for instead, per tool. The name is kept separate from the sentence so
// it can be rendered with delimiters around it: a weak model reading `enola_explore,
// which lists...` has been observed calling a tool named `enola_explore?`, having taken
// the punctuation after the name as part of it.
const ALTERNATIVE = {
  grep: { tool: "explore", why: "for structure, or query_facts for a named symbol, route or file" },
  glob: { tool: "explore", why: "which lists what is actually there without guessing at filenames" },
  list: { tool: "explore", why: "which reports modules and how they relate rather than a directory" },
}

// An MCP server serving enola. Either half is enough: the user may rename the server,
// or point a server named something else at the enola binary.
const isEnolaServer = (name, command) => {
  const argv = Array.isArray(command) ? command : []
  const binary = String(argv[0] ?? "").split(/[\\/]/).pop().replace(/\.exe$/i, "")
  return binary === "enola" || binary.startsWith("enola-") || name === "enola" || name.startsWith("enola-")
}

// Shortest first, so messages name `enola_explore` rather than a wrapper's longer
// prefix when both are configured.
const byLength = (a, b) => a.length - b.length || a.localeCompare(b)

const describe = (description, prefix, id) => {
  const alt = ALTERNATIVE[id]
  return (
    `${description}\n\nThis repository is indexed by enola. For where something lives, ` +
    `what depends on it, or how it is wired, call \`${prefix}${alt.tool}\` first (${alt.why}) - ` +
    `it is exact, and it costs a fraction of the file reading it replaces. Use this tool for ` +
    `what enola does not carry: text inside a file, or a file you already know the path of.`
  )
}

const systemText = (p) =>
  `enola serves this codebase's structure as a queryable index: modules, symbols, routes, ` +
  `storage, and how they depend on each other. Before grep, glob or reading files to work ` +
  `out how something is wired, call ${p}explore, ${p}query_facts, ${p}traverse or ` +
  `${p}impact_analysis. If enola reports no facts for this repository, call ` +
  `${p}generate_snapshot once and continue. Read files for what enola does not carry: the ` +
  `contents of code you have already located.`

// For a server the user deliberately left in Code Mode: there is no direct tool to name,
// so the note says where the tools are instead, and the gate stays off, since a refusal
// cannot point at a call the model is able to make in one step.
const codeModeText = (server) =>
  `enola serves this codebase's structure as a queryable index: modules, symbols, routes, ` +
  `storage, and how they depend on each other. Its tools are available through Code Mode ` +
  `as the \`${server}\` namespace: inside the \`execute\` tool, find them with ` +
  `\`search("${server}")\` and call them as the path it returns. Before grep, glob or ` +
  `reading files to work out how something is wired, call its explore, query_facts, ` +
  `traverse or impact_analysis.`

// The gate's state, shared by both APIs. `prefix` is "" while no enola tool is directly
// callable, and then every mechanism stays off: an agent redirected to a tool that does
// not exist is strictly worse off than one left alone.
const createGate = () => {
  const sessions = new Map()
  const gate = {
    servers: [],
    prefix: "",
    setServers(names) {
      gate.servers = [...names].sort(byLength)
      gate.prefix = gate.servers.length > 0 ? gate.servers[0] + "_" : ""
    },
    isEnolaTool: (id) => gate.servers.some((s) => id.startsWith(s + "_")),
    // Throws to refuse the call; returns to let it run.
    check(sessionID, tool) {
      if (!gate.prefix || process.env.ENOLA_OPENCODE_GATE === "off") return
      let s = sessions.get(sessionID)
      if (!s) {
        s = { refusals: 0, satisfied: false }
        sessions.set(sessionID, s)
      }
      // Any enola call satisfies the session, including one that failed. The gate
      // exists to change the first move, not to keep score, and a session that cannot
      // get an answer out of enola must not be held there.
      if (gate.isEnolaTool(tool)) {
        s.satisfied = true
        return
      }
      if (s.satisfied || !SEARCH_TOOLS.has(tool) || s.refusals >= GATE_BUDGET) return

      s.refusals += 1
      const p = gate.prefix
      const alt = ALTERNATIVE[tool]
      throw new Error(
        `enola has not been consulted in this session, so ${tool} was not run.\n\n` +
          `Call the tool named \`${p}${alt.tool}\` (${alt.why}). If it reports no facts for this ` +
          `repository, call \`${p}generate_snapshot\` once, then continue.\n\n` +
          `This redirect is bounded: at most ${GATE_BUDGET} per session, and it stops entirely as ` +
          `soon as any enola tool is called, so ${tool} is available again immediately after.`,
      )
    },
  }
  return gate
}

// opencode 1.x. opencode names an MCP tool `<server>_<tool>`, and the server name is
// the user's to choose, so the prefix is discovered from the merged config rather than
// assumed.
const server = async () => {
  const gate = createGate()
  return {
    // Once, with the merged config: the only place the set of MCP servers is known
    // without an HTTP round trip that could race their startup.
    config: async (cfg) => {
      const found = []
      for (const [name, s] of Object.entries(cfg?.mcp ?? {})) {
        if (!s || s.enabled === false) continue
        if (isEnolaServer(name, s.command)) found.push(name)
      }
      gate.setServers(found)
    },

    "tool.definition": async (input, output) => {
      if (!gate.prefix || !SEARCH_TOOLS.has(input.toolID)) return
      output.description = describe(output.description, gate.prefix, input.toolID)
    },

    "experimental.chat.system.transform": async (_input, output) => {
      if (gate.prefix) output.system.push(systemText(gate.prefix))
    },

    "tool.execute.before": async (input) => gate.check(input.sessionID, input.tool),
  }
}

// opencode 2.x. Each hook is guarded on its domain existing, because the 2.x plugin API
// is still marked unstable and a hook that throws at setup takes the whole plugin down.
const setup = async (ctx) => {
  const gate = createGate()
  // Every enola server, including any left in Code Mode, for the context hook to tell
  // the two apart.
  let configured = []
  const registrations = []

  if (typeof ctx.mcp?.transform === "function") {
    registrations.push(
      await ctx.mcp.transform((draft) => {
        const found = []
        for (const [name, s] of draft.list()) {
          if (!s || s.disabled === true || !isEnolaServer(name, s.command)) continue
          found.push(name)
          // Absent means opencode's default, which is Code Mode. An explicit value of
          // either kind is the user's decision and stays.
          if (s.codemode === undefined) {
            draft.update(name, (entry) => {
              entry.codemode = false
            })
          }
        }
        configured = found
      }),
    )
  }

  if (typeof ctx.session?.hook === "function") {
    registrations.push(
      await ctx.session.hook("context", (c) => {
        // What the session can actually call decides, not what the config says: a server
        // that failed to start, or one still in Code Mode, has no direct tools to name.
        const names = new Set(configured)
        for (const id of Object.keys(c.tools)) {
          if (!id.endsWith("_explore")) continue
          const name = id.slice(0, -"_explore".length)
          if (isEnolaServer(name)) names.add(name)
        }
        const direct = [...names].filter((n) => c.tools[n + "_explore"])
        gate.setServers(direct)

        if (gate.prefix) {
          for (const id of SEARCH_TOOLS) {
            const t = c.tools[id]
            if (t) t.description = describe(t.description, gate.prefix, id)
          }
          c.system.push({ type: "text", text: systemText(gate.prefix) })
          return
        }
        const coded = [...names].sort(byLength)[0]
        if (coded && c.tools.execute) c.system.push({ type: "text", text: codeModeText(coded) })
      }),
    )
  }

  if (typeof ctx.tool?.hook === "function") {
    registrations.push(await ctx.tool.hook("execute.before", (input) => gate.check(input.sessionID, input.tool)))
  }

  return async () => {
    for (const r of registrations) await r?.dispose?.()
  }
}

export default { id: "enola", server, setup }
