package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	cDim    = lipgloss.Color("245")
	cBorder = lipgloss.Color("240")
	cBlue   = lipgloss.Color("39")
	cGreen  = lipgloss.Color("42")
	cCyan   = lipgloss.Color("44")
	cPurple = lipgloss.Color("141")
	cYellow = lipgloss.Color("214")
	cRed    = lipgloss.Color("196")

	sDim    = lipgloss.NewStyle().Foreground(cDim)
	sBorder = lipgloss.NewStyle().Foreground(cBorder)
	sBold   = lipgloss.NewStyle().Bold(true)
	sSel    = lipgloss.NewStyle().Reverse(true)
)

func fg(c lipgloss.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

func (m model) View() string {
	if m.width == 0 {
		return "starting…"
	}
	W, H := max(m.width, 60), m.height
	listW := max(28, min(60, W*2/5))
	bodyH := max(3, H-2)

	out := []string{m.header(W)}
	keys := box(m.keysTitle(), m.keyLines(listW-2, bodyH-2), listW, bodyH, m.focus == focusList)
	val := box(m.valueTitle(), m.valueView(W-listW-2, bodyH-2), W-listW, bodyH, m.focus == focusValue)
	out = append(out, joinH(keys, val)...)
	out = append(out, m.footer(W))
	if len(out) > H {
		out = out[:H]
	}
	for i := range out {
		out[i] = paint(out[i], W)
	}
	return strings.Join(out, "\n")
}

func (m model) header(W int) string {
	label := m.cfg.label
	if m.cfg.name != "" {
		label = m.cfg.name + " · " + label
	}
	left := sBold.Render(" Redis top") + sDim.Render(" · "+label)
	extra := ""
	if m.in.version != "" {
		extra = sDim.Render(fmt.Sprintf(" · v%s %s · up %s", m.in.version, m.in.role, fmtDur(m.in.uptime)))
	}
	right := fg(cRed).Bold(true).Render("● offline ")
	if m.inErr == nil {
		hit := "–"
		if t := m.in.hits + m.in.misses; t > 0 {
			hit = fmt.Sprintf("%.0f%%", float64(m.in.hits)/float64(t)*100)
		}
		right = fmt.Sprintf("mem %s · %s %s · %s ops/s · hits %s · %s %s ",
			fg(cBlue).Render(m.in.memory), fmtInt(m.in.clients), plural(m.in.clients, "client", "clients"),
			fg(cGreen).Render(fmtInt(m.in.ops)), hit, fmtInt(m.in.keys), plural(m.in.keys, "key", "keys"))
	}
	// On a narrow terminal the version and uptime go first, then the server stats.
	if ansi.StringWidth(left+extra+right) < W {
		left += extra
	}
	gap := W - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return ansi.Truncate(left, W, "…")
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m model) footer(W int) string {
	if m.editing {
		return " MATCH " + fg(cBlue).Render(m.input) + "█" + sDim.Render("   enter apply · esc cancel · ctrl+u clear · empty matches every key")
	}
	keys := " ↑↓ move · enter value · / match · r refresh · t theme · q quit"
	if m.focus == focusValue {
		keys = " ↑↓ pgup pgdn scroll · esc keys · r reload value · t theme · q quit"
	}
	var status string
	switch {
	case m.scanErr != nil:
		status = fg(cRed).Render("scan: " + shortErr(m.scanErr))
	case m.inErr != nil:
		status = fg(cRed).Render("Redis: " + shortErr(m.inErr))
	}
	gap := W - ansi.StringWidth(keys) - ansi.StringWidth(status) - 1
	if gap < 1 {
		if status != "" {
			return " " + ansi.Truncate(status, W-1, "…")
		}
		return ansi.Truncate(sDim.Render(keys), W, "…")
	}
	return sDim.Render(keys) + strings.Repeat(" ", gap) + status + " "
}

func (m model) keysTitle() string {
	state := fg(cYellow).Render("scanning…")
	switch {
	case m.scanErr != nil:
		state = fg(cRed).Render("error · r to retry")
	case m.done:
		state = sDim.Render("all")
	case !m.scanning:
		state = sDim.Render("more ↓")
	}
	t := fmt.Sprintf("Keys %s %s", fmtInt(int64(len(m.keys))), state)
	if m.pattern != "" && m.pattern != "*" {
		t += " · " + fg(cPurple).Render(printable(m.pattern))
	}
	return t
}

func (m model) keyLines(inner, rows int) []string {
	if len(m.keys) == 0 {
		switch {
		case m.scanning:
			return []string{sDim.Render(" scanning…")}
		case m.scanErr != nil:
			return []string{fg(cRed).Render(" " + shortErr(m.scanErr))}
		default:
			return []string{sDim.Render(" no keys match")}
		}
	}
	off := max(0, min(m.sel-rows/2, len(m.keys)-rows))
	var lines []string
	for i := off; i < len(m.keys) && i < off+rows; i++ {
		line := ansi.Truncate(" "+printable(m.keys[i]), inner, "…")
		if i == m.sel && m.keys[i] == m.selected {
			line = sSel.Render(line + strings.Repeat(" ", max(0, inner-ansi.StringWidth(line))))
		}
		lines = append(lines, line)
	}
	return lines
}

func (m model) valueTitle() string {
	switch {
	case m.selected == "":
		return "Value"
	case m.loading && (m.val == nil || m.val.key != m.selected):
		return "Value · " + sDim.Render("loading…")
	}
	t := "Value"
	if m.val != nil {
		t += " · " + fg(cCyan).Render(m.val.typ)
	}
	if m.loading {
		t += sDim.Render(" · refreshing…")
	}
	return t
}

func (m model) valueView(inner, rows int) []string {
	lines := m.valueLines(inner)
	off := min(m.valOff, max(0, len(lines)-rows))
	return lines[off:]
}

// valueLines is the value pane's whole content; the pane shows a window of it.
func (m model) valueLines(inner int) []string {
	switch {
	case m.selected == "":
		return nil
	case m.valErr != nil:
		return []string{fg(cRed).Render(" " + shortErr(m.valErr))}
	case m.val == nil || m.val.key != m.selected:
		return nil
	}
	v := m.val
	lines := []string{}
	for _, l := range hardWrap(printable(v.key), inner-2) {
		lines = append(lines, " "+sBold.Render(l))
	}
	if v.typ == "none" {
		return append(lines, "", fg(cYellow).Render(" this key no longer exists"))
	}
	meta := []string{v.typ}
	if v.encoding != "" {
		meta = append(meta, v.encoding)
	}
	meta = append(meta, ttlText(v))
	if v.memory >= 0 {
		meta = append(meta, fmtBytes(v.memory)+" in memory")
	}
	if v.typ == "string" {
		meta = append(meta, fmtBytes(v.length))
	} else {
		meta = append(meta, fmtInt(v.length)+" "+plural(v.length, "element", "elements"))
	}
	lines = append(lines, sDim.Render(" "+strings.Join(meta, " · ")), "")

	switch v.typ {
	case "string":
		for _, l := range stringLines(v.str, inner-2) {
			lines = append(lines, " "+l)
		}
		if v.length > int64(len(v.str)) {
			lines = append(lines, sDim.Render(fmt.Sprintf(" … showing the first %s of %s", fmtBytes(int64(len(v.str))), fmtBytes(v.length))))
		}
	case "hash", "zset", "list", "stream":
		kw := 0
		for _, it := range v.items {
			kw = max(kw, ansi.StringWidth(printable(it.k)))
		}
		kw = min(kw, inner/3)
		for _, it := range v.items {
			k := ansi.Truncate(printable(it.k), kw, "…")
			lines = append(lines, ansi.Truncate(fmt.Sprintf(" %s%s  %s",
				fg(cBlue).Render(k), strings.Repeat(" ", kw-ansi.StringWidth(k)), printable(it.v)), inner, "…"))
		}
	case "set":
		for _, it := range v.items {
			lines = append(lines, ansi.Truncate(" "+printable(it.k), inner, "…"))
		}
	default:
		lines = append(lines, sDim.Render(" redis-top can't show this type yet"))
	}
	if v.typ != "string" && int64(len(v.items)) < v.length {
		lines = append(lines, sDim.Render(fmt.Sprintf(" … showing %s of %s", fmtInt(int64(len(v.items))), fmtInt(v.length))))
	}
	return lines
}

// valueMaxOff is how far the value pane can scroll.
func (m model) valueMaxOff() int {
	W := max(m.width, 60)
	listW := max(28, min(60, W*2/5))
	rows := max(1, m.height-4)
	return max(0, len(m.valueLines(W-listW-2))-rows)
}

func ttlText(v *value) string {
	if v.pttl < 0 {
		return "no expiry"
	}
	left := time.Duration(v.pttl)*time.Millisecond - time.Since(v.at)
	if left <= 0 {
		return fg(cYellow).Render("expired")
	}
	return fg(cYellow).Render("expires in " + fmtDur(left))
}

// stringLines shows JSON indented, text as wrapped lines, and anything else as a hex dump.
func stringLines(s string, w int) []string {
	var buf bytes.Buffer
	if t := strings.TrimSpace(s); (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) &&
		json.Indent(&buf, []byte(t), "", "  ") == nil {
		s = buf.String()
	}
	if !isText(s) {
		return hexDump([]byte(s))
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\t", "    "), "\n") {
		lines = append(lines, hardWrap(strings.TrimRight(l, "\r"), w)...)
	}
	return lines
}

func isText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' {
			return false
		}
	}
	return true
}

func hexDump(b []byte) []string {
	var lines []string
	for i := 0; i < len(b); i += 16 {
		row := b[i:min(i+16, len(b))]
		var hex, text strings.Builder
		for j := range 16 {
			if j < len(row) {
				fmt.Fprintf(&hex, "%02x ", row[j])
				if row[j] >= 0x20 && row[j] < 0x7f {
					text.WriteByte(row[j])
				} else {
					text.WriteByte('.')
				}
			} else {
				hex.WriteString("   ")
			}
		}
		lines = append(lines, fmt.Sprintf("%08x  %s %s", i, hex.String(), sDim.Render(text.String())))
	}
	return lines
}

// printable shows control characters and invalid UTF-8 as Go escapes, so a key can't
// move the cursor or change colours.
func printable(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

func hardWrap(s string, w int) []string {
	w = max(w, 1)
	r := []rune(s)
	if len(r) == 0 {
		return []string{""}
	}
	var lines []string
	for len(r) > 0 {
		n := 0
		width := 0
		for n < len(r) {
			cw := ansi.StringWidth(string(r[n]))
			if width+cw > w && n > 0 {
				break
			}
			width += cw
			n++
		}
		lines = append(lines, string(r[:n]))
		r = r[n:]
	}
	return lines
}

// box draws a rounded border with a title. A focused box has a brighter border.
func box(title string, body []string, w, height int, focused bool) []string {
	inner := w - 2
	border := sBorder
	if focused {
		border = fg(cBlue)
	}
	title = ansi.Truncate(title, inner-4, "…")
	top := border.Render("╭─ ") + sBold.Render(title) + " "
	top += border.Render(strings.Repeat("─", max(0, inner-3-ansi.StringWidth(title))) + "╮")
	lines := []string{top}
	for i := 0; i < height-2; i++ {
		l := ""
		if i < len(body) {
			l = ansi.Truncate(body[i], inner, "…")
		}
		lines = append(lines, border.Render("│")+l+strings.Repeat(" ", max(0, inner-ansi.StringWidth(l)))+border.Render("│"))
	}
	return append(lines, border.Render("╰"+strings.Repeat("─", inner)+"╯"))
}

func joinH(boxes ...[]string) []string {
	n := 0
	for _, b := range boxes {
		n = max(n, len(b))
	}
	out := make([]string, n)
	for _, b := range boxes {
		w := 0
		if len(b) > 0 {
			w = ansi.StringWidth(b[0])
		}
		for i := 0; i < n; i++ {
			if i < len(b) {
				out[i] += b[i]
			} else {
				out[i] += strings.Repeat(" ", w)
			}
		}
	}
	return out
}

func fmtInt(v int64) string {
	s := strconv.FormatInt(v, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

func fmtBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
}

func fmtDur(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%02dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func shortErr(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(s); len(r) > 70 {
		s = string(r[:70]) + "…"
	}
	return s
}
