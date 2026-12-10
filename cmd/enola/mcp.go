package main

import (
	"fmt"
	"strings"
)

// mcpHelp is `enola mcp --help`. mcp is cmd/enola's own subcommand, like upgrade,
// because the server is built here and nowhere else.
func mcpHelp(bin, footer string) string {
	return "Usage: " + bin + " mcp [--no-dashboard] [repo_path|config_path]\n\n" +
		"Serve enola's tools to an MCP client over stdio. This is what an agent's\n" +
		"MCP config should run. A bare `" + bin + "` serves the same way when its\n" +
		"input is not a terminal, which is how every MCP client starts it, so\n" +
		"configs that run it keep working. At a terminal a bare `" + bin + "` shows a\n" +
		"welcome instead; `" + bin + " mcp`, or ENOLA_MCP=1, serves there too.\n\n" +
		"Options:\n" +
		"  --no-dashboard  do not start the localhost dashboard alongside the server\n" +
		footer
}

// checkMCPArgs refuses what `mcp` cannot mean. A one-shot flag such as --generate
// ends the process instead of serving, so `enola mcp --generate` would not start the
// server its first word asks for.
func checkMCPArgs(bin string, args []string) error {
	for _, a := range args {
		if a == "--no-dashboard" || !strings.HasPrefix(a, "-") {
			continue
		}
		return fmt.Errorf("%s mcp takes only --no-dashboard and [repo_path|config_path], not %s\n\n"+
			"Run it without mcp: %s %s", bin, a, bin, strings.Join(args, " "))
	}
	return nil
}
