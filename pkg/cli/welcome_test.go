package cli

import (
	"regexp"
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

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m|\x1b\]8;;[^\x1b]*\x1b\\`)

// boxRows returns the box's rows as a terminal shows them, escapes removed.
func boxRows(out string) []string {
	var rows []string
	for _, l := range strings.Split(ansi.ReplaceAllString(out, ""), "\n") {
		if strings.HasPrefix(l, "╭") || strings.HasPrefix(l, "│") || strings.HasPrefix(l, "╰") {
			rows = append(rows, l)
		}
	}
	return rows
}

// The cat shows in colour when there is room, and the box stays rectangular with it.
func TestWelcomeCat(t *testing.T) {
	withCat := Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: 120, Color: true})
	if !strings.Contains(withCat, "\x1b[48;2;"+mascotPalette['y']+"m") {
		t.Fatalf("no cat in a wide colour terminal")
	}
	rows := boxRows(withCat)
	want := utf8.RuneCountInString(rows[0])
	for _, r := range rows {
		if got := utf8.RuneCountInString(r); got != want {
			t.Errorf("row is %d wide, top edge %d: %q", got, want, r)
		}
	}
	if want > 100 {
		t.Errorf("the box with the cat is %d columns, wider than intended", want)
	}

	// Too narrow for the cat, wide enough for the box: the cat goes, the box stays.
	textBox := utf8.RuneCountInString(boxRows(Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: 120}))[0])
	narrow := Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: textBox + 1, Color: true})
	if strings.Contains(narrow, "\x1b[48;2;"+mascotPalette['y']+"m") {
		t.Errorf("cat drawn where it does not fit")
	}
	if len(boxRows(narrow)) == 0 {
		t.Errorf("box dropped where it fits")
	}
	// No colour, no cat: half blocks without colour are noise.
	if strings.ContainsAny(Welcome(WelcomeOptions{Bin: "enola", Version: "dev", Width: 120}), "▀▄") {
		t.Errorf("cat drawn without colour")
	}
}

// Every sprite row is as wide as the first, and only palette letters appear.
func TestMascotSprite(t *testing.T) {
	for i, r := range mascot {
		if len(r) != mascotWidth() {
			t.Errorf("row %d is %d wide, want %d", i, len(r), mascotWidth())
		}
		for _, c := range []byte(r) {
			if _, ok := mascotPalette[c]; !ok && c != '.' {
				t.Errorf("row %d: %q is not in the palette", i, c)
			}
		}
	}
}
