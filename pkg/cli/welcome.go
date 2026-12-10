package cli

import (
	"os"
	"strings"
	"unicode/utf8"
)

// ShowWelcome reports whether a bare `enola` should greet a person instead of
// serving MCP over stdio. Every MCP client starts the binary with pipes on stdin
// and stdout, never a terminal, so the server is what a client always gets; a
// person typing `enola` in a shell gets a short welcome instead of a process that
// silently waits on stdin.
//
// ENOLA_MCP forces the server even at a terminal, for anyone driving it by hand.
// ENOLA_NO_PROMPTS, which integrations set when nothing reads enola's output, does
// the same, so a client that happens to attach a pseudo-terminal still gets a server.
func ShowWelcome(in, out *os.File) bool {
	return shouldShowWelcome(os.Getenv("ENOLA_MCP"), os.Getenv("ENOLA_NO_PROMPTS"), isTerminal(in), isTerminal(out))
}

func shouldShowWelcome(forceMCP, noPrompts string, inTTY, outTTY bool) bool {
	return forceMCP == "" && noPrompts == "" && inTTY && outTTY
}

// WelcomeColor reports whether the welcome may use colour: not when NO_COLOR is set
// (no-color.org) or the terminal says it cannot.
func WelcomeColor() bool {
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// WelcomeOptions is what the welcome screen is drawn for.
type WelcomeOptions struct {
	Bin     string
	Version string
	Width   int  // terminal columns; the box is dropped when it does not fit
	Color   bool // ANSI colour and clickable links
}

const (
	welcomeRepo     = "https://github.com/enola-labs/enola"
	welcomeHomepage = "https://enola.tech"
)

// span is a run of text in one style. Its visible width is its rune count: every
// character the welcome uses is one column wide.
type span struct {
	text  string
	style string // an SGR parameter list, "" for plain
	link  string // an OSC 8 target, "" for none
}

type line []span

func (l line) width() int {
	n := 0
	for _, s := range l {
		n += utf8.RuneCountInString(s.text)
	}
	return n
}

func (l line) render(color bool) string {
	var b strings.Builder
	for _, s := range l {
		text := s.text
		if color && s.link != "" {
			text = "\x1b]8;;" + s.link + "\x1b\\" + text + "\x1b]8;;\x1b\\"
		}
		if color && s.style != "" {
			text = "\x1b[" + s.style + "m" + text + "\x1b[0m"
		}
		b.WriteString(text)
	}
	return b.String()
}

const (
	sgrBold   = "1"
	sgrDim    = "2"
	sgrYellow = "38;2;228;209;113" // the logo's #E4D171
)

// welcomeLines is the text column: who this is, how to start, where to go next.
func welcomeLines(o WelcomeOptions) []line {
	bin := o.Bin
	if bin == "" {
		bin = "enola"
	}
	ver := o.Version
	if ver != "" && ver[0] >= '0' && ver[0] <= '9' {
		ver = "v" + ver
	}
	steps := [][2]string{
		{bin + " --generate .", "snapshot this repo"},
		{bin + " install --hooks", "connect your coding agents"},
		{bin + " dashboard --open", "explore it in a browser"},
		{bin + " --help", "every command and flag"},
	}
	cmdWidth := 0
	for _, s := range steps {
		cmdWidth = max(cmdWidth, utf8.RuneCountInString(s[0]))
	}
	lines := []line{
		{{text: "Welcome to " + bin, style: sgrBold}, {text: " " + ver, style: sgrDim}},
		{{text: "Every repository. And how they connect."}},
		{{text: "Architecture checks for every pull request.", style: sgrDim}},
		{},
		{{text: "Get started", style: sgrBold}},
	}
	for _, s := range steps {
		pad := strings.Repeat(" ", cmdWidth-utf8.RuneCountInString(s[0])+2)
		lines = append(lines, line{{text: s[0]}, {text: pad + s[1], style: sgrDim}})
	}
	return append(lines,
		line{},
		line{{text: "★ ", style: sgrYellow}, {text: "Star us on GitHub   "}, {text: "github.com/enola-labs/enola", style: sgrDim, link: welcomeRepo}},
		line{{text: "» ", style: sgrYellow}, {text: "Join the newsletter "}, {text: "enola.tech", style: sgrDim, link: welcomeHomepage}},
	)
}

// Welcome renders the screen a bare `enola` shows at a terminal: the text column in
// a rounded box, or the bare column when the box does not fit, then a note that MCP
// clients still get the server.
func Welcome(o WelcomeOptions) string {
	lines := welcomeLines(o)
	inner := 0
	for _, l := range lines {
		inner = max(inner, l.width())
	}
	bin := o.Bin
	if bin == "" {
		bin = "enola"
	}
	note := line{{text: "MCP clients still get the server, as before. " + bin + " mcp serves from here too.", style: sgrDim}}

	var b strings.Builder
	b.WriteString("\n")
	const pad = 3 // columns between the border and the text, each side
	if o.Width > 0 && o.Width < inner+2*pad+2 {
		for _, l := range lines {
			b.WriteString(" " + l.render(o.Color) + "\n")
		}
		b.WriteString("\n " + note.render(o.Color) + "\n")
		return b.String()
	}
	border := func(s string) string {
		if !o.Color {
			return s
		}
		return "\x1b[" + sgrYellow + "m" + s + "\x1b[0m"
	}
	edge := strings.Repeat("─", inner+2*pad)
	empty := border("│") + strings.Repeat(" ", inner+2*pad) + border("│") + "\n"
	b.WriteString(border("╭"+edge+"╮") + "\n")
	b.WriteString(empty)
	for _, l := range lines {
		b.WriteString(border("│") + strings.Repeat(" ", pad) + l.render(o.Color) +
			strings.Repeat(" ", inner-l.width()+pad) + border("│") + "\n")
	}
	b.WriteString(empty)
	b.WriteString(border("╰"+edge+"╯") + "\n")
	b.WriteString(" " + note.render(o.Color) + "\n")
	return b.String()
}
