package cli

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShouldShowWelcome(t *testing.T) {
	for _, tc := range []struct {
		name              string
		forceMCP, noPromp string
		in, out           bool
		want              bool
	}{
		{"person at a terminal", "", "", true, true, true},
		{"MCP client: pipes both ways", "", "", false, false, false},
		{"stdin piped", "", "", false, true, false},
		{"stdout piped", "", "", true, false, false},
		{"ENOLA_MCP forces the server", "1", "", true, true, false},
		{"ENOLA_NO_PROMPTS forces the server", "", "1", true, true, false},
	} {
		if got := shouldShowWelcome(tc.forceMCP, tc.noPromp, tc.in, tc.out); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Every row of the box is as wide as its top edge, so the right border lines up.
func TestWelcomeBoxIsRectangular(t *testing.T) {
	out := Welcome(WelcomeOptions{Bin: "enola", Version: "0.6.0", Width: 120})
	var rows []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "╭") || strings.HasPrefix(l, "│") || strings.HasPrefix(l, "╰") {
			rows = append(rows, l)
		}
	}
	if len(rows) < 3 {
		t.Fatalf("no box drawn:\n%s", out)
	}
	want := utf8.RuneCountInString(rows[0])
	for _, r := range rows {
		if got := utf8.RuneCountInString(r); got != want {
			t.Errorf("row is %d wide, top edge %d: %q", got, want, r)
		}
	}
	if !strings.Contains(out, "Welcome to enola v0.6.0") {
		t.Errorf("release version not shown as v0.6.0:\n%s", out)
	}
}

func TestWelcomeNarrowDropsBox(t *testing.T) {
	out := Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: 40})
	if strings.ContainsAny(out, "╭│╰") {
		t.Errorf("box drawn in 40 columns:\n%s", out)
	}
	if !strings.Contains(out, "enola --generate .") {
		t.Errorf("get-started steps missing:\n%s", out)
	}
}

func TestWelcomeNoColorHasNoEscapes(t *testing.T) {
	if out := Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: 120}); strings.Contains(out, "\x1b") {
		t.Errorf("escape sequence without colour:\n%q", out)
	}
	if out := Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: 120, Color: true}); !strings.Contains(out, "\x1b]8;;"+welcomeRepo) {
		t.Errorf("no clickable repository link with colour on")
	}
}
