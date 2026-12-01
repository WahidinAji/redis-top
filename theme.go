package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// A theme paints its own background, so the dashboard looks the same in a light or dark
// terminal. "terminal" keeps the terminal's own background and colours.
type theme struct {
	name                                                 string
	bg, fg, dim, border                                  lipgloss.Color
	blue, green, cyan, purple, yellow, red, selFg, selBg lipgloss.Color
}

var themes = []theme{
	{name: "dark", bg: "#1a1b26", fg: "#c0caf5", dim: "#737aa2", border: "#3b4261",
		blue: "#7aa2f7", green: "#9ece6a", cyan: "#7dcfff", purple: "#bb9af7", yellow: "#e0af68", red: "#f7768e",
		selFg: "#1a1b26", selBg: "#7aa2f7"},
	{name: "light", bg: "#f5f5f7", fg: "#343b58", dim: "#8990b3", border: "#c4c8da",
		blue: "#2e7de9", green: "#587539", cyan: "#007197", purple: "#9854f1", yellow: "#8c6c3e", red: "#f52a65",
		selFg: "#f5f5f7", selBg: "#2e7de9"},
	{name: "terminal", dim: "245", border: "240",
		blue: "39", green: "42", cyan: "44", purple: "141", yellow: "214", red: "196"},
}

// paintPrefix sets the theme's background and text colour; empty for the terminal theme.
var paintPrefix string

func applyTheme(t theme) {
	cDim, cBorder = t.dim, t.border
	cBlue, cGreen, cCyan, cPurple, cYellow, cRed = t.blue, t.green, t.cyan, t.purple, t.yellow, t.red
	sDim = lipgloss.NewStyle().Foreground(cDim)
	sBorder = lipgloss.NewStyle().Foreground(cBorder)
	sSel = lipgloss.NewStyle().Reverse(true)
	sSelDim = lipgloss.NewStyle().Background(t.border)
	cChipFg = "0"
	if t.selBg != "" {
		sSel = lipgloss.NewStyle().Foreground(t.selFg).Background(t.selBg)
		sSelDim = lipgloss.NewStyle().Foreground(t.fg).Background(t.border)
		cChipFg = t.bg
	}
	paintPrefix = ""
	if t.bg != "" {
		s := lipgloss.NewStyle().Background(t.bg).Foreground(t.fg).Render("x")
		if i := strings.Index(s, "x"); i > 0 {
			paintPrefix = s[:i]
		}
	}
}

// Sequences that drop the theme's background or text colour: full resets, and resets of just
// the text (39) or background (49) colour.
var resets = []string{"\x1b[0m", "\x1b[m", "\x1b[39m", "\x1b[49m"}

// paint fills a whole line with the theme's background, setting the theme colours again
// after every reset inside the line.
func paint(line string, width int) string {
	if paintPrefix == "" {
		return line
	}
	for _, r := range resets {
		line = strings.ReplaceAll(line, r, r+paintPrefix)
	}
	return paintPrefix + line + strings.Repeat(" ", max(0, width-ansi.StringWidth(line))) + "\x1b[0m"
}

func themeIndex(name string) int {
	for i, t := range themes {
		if t.name == name {
			return i
		}
	}
	return -1
}

func themeFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "redis-top", "theme")
}

// savedTheme is the theme picked last time with `t`, or dark.
func savedTheme() int {
	if f := themeFile(); f != "" {
		if data, err := os.ReadFile(f); err == nil {
			if i := themeIndex(strings.TrimSpace(string(data))); i >= 0 {
				return i
			}
		}
	}
	return 0
}

func saveTheme(i int) {
	f := themeFile()
	if f == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err == nil {
		_ = os.WriteFile(f, []byte(themes[i].name+"\n"), 0o644)
	}
}
