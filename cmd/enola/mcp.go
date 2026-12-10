package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/updatecheck"
	"github.com/enola-labs/enola/internal/version"
	"github.com/enola-labs/enola/pkg/cli"
	"github.com/enola-labs/enola/pkg/command"
)

// mcpOrWelcome settles what a run with no command is for, before anything else
// reads the arguments.
//
// `mcp` is the stdio MCP server asked for by name: what a bare `enola` does when an
// MCP client starts it. The word comes off and the run goes on to the server, with
// its positional repository or config.
//
// A bare `enola` typed at a terminal greets the person and exits instead: a stdio
// server there only waits, silently, for JSON-RPC nobody will type. An MCP client
// never gets the welcome, because it starts enola with pipes, not a terminal.
func mcpOrWelcome(cmds *command.Runner, args []string) []string {
	bin := binary().Name
	if len(args) > 0 && args[0] == "mcp" {
		if command.HelpRequested(args[1:]) {
			fmt.Fprint(os.Stderr, mcpHelp(bin, cmds.HelpFooter("mcp")))
			os.Exit(2)
		}
		if err := checkMCPArgs(bin, args[1:]); err != nil {
			clilog.Fatalf("%v", err)
		}
		return args[1:]
	}
	if len(args) == 0 && cli.ShowWelcome(os.Stdin, os.Stdout) {
		command.SpawnUpdateRefresh()
		fmt.Print(cli.Welcome(cli.WelcomeOptions{
			Bin:     bin,
			Version: version.Version,
			Width:   clilog.Width(os.Stdout),
			Color:   cli.WelcomeColor(),
		}))
		updatecheck.Fprint(os.Stdout, engine.ExtractorVersion())
		os.Exit(0)
	}
	return args
}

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
