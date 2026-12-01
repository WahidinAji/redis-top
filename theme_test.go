package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func TestPaintKeepsThemeColoursAfterEveryReset(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	for _, th := range themes {
		applyTheme(th)
		line := sDim.Render("dim") + " plain " + sBold.Render("bold") + fg(cRed).Render("red") +
			sSel.Render("selected") + " tail\x1b[39m fg-reset\x1b[49m bg-reset"
		got := paint(line, 80)

		if th.bg == "" {
			if got != line {
				t.Errorf("%s: the terminal theme must not change lines", th.name)
			}
			continue
		}
		if paintPrefix == "" {
			t.Fatalf("%s: no background sequence", th.name)
		}
		if !strings.HasPrefix(got, paintPrefix) {
			t.Errorf("%s: line doesn't start with the theme colours", th.name)
		}
		body := strings.TrimSuffix(got, "\x1b[0m")
		for _, r := range resets {
			for i := strings.Index(body, r); i >= 0; {
				if !strings.HasPrefix(body[i+len(r):], paintPrefix) {
					t.Errorf("%s: %q is not followed by the theme colours", th.name, r)
				}
				next := strings.Index(body[i+len(r):], r)
				if next < 0 {
					break
				}
				i += len(r) + next
			}
		}
		if w := ansi.StringWidth(got); w != 80 {
			t.Errorf("%s: painted width %d, want 80", th.name, w)
		}
	}
}

func TestThemeIndex(t *testing.T) {
	for i, th := range themes {
		if themeIndex(th.name) != i {
			t.Errorf("themeIndex(%q) != %d", th.name, i)
		}
	}
	if themeIndex("nope") != -1 {
		t.Error("unknown theme should be -1")
	}
}
