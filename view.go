package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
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
	cChipFg = lipgloss.Color("0") // text on a coloured chip

	sDim    = lipgloss.NewStyle().Foreground(cDim)
	sBorder = lipgloss.NewStyle().Foreground(cBorder)
	sBold   = lipgloss.NewStyle().Bold(true)
	sSel    = lipgloss.NewStyle().Reverse(true)
	sSelDim = lipgloss.NewStyle().Background(cBorder) // the selection while the value pane has focus
)

func fg(c lipgloss.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

func chip(text string, c lipgloss.Color) string {
	return lipgloss.NewStyle().Background(c).Foreground(cChipFg).Bold(true).Render(" " + text + " ")
}

type layout struct {
	W, H, statsH, bodyH, listW, listRows, valRows int
}

// layout splits the screen: header, stats panels when there's room, key tree and value pane, footer.
func (m model) layout() layout {
	W, H := max(m.width, 60), max(m.height, 12)
	statsH := 0
	if H >= 24 && W >= 90 {
		statsH = 7
	}
	bodyH := H - 2 - statsH
	listW := max(34, min(72, W*9/20))
	return layout{W: W, H: H, statsH: statsH, bodyH: bodyH, listW: listW,
		listRows: bodyH - 2, valRows: max(1, bodyH-4)}
}

// listOff is the first row on screen, keeping the cursor near the middle.
func (m model) listOff(rows int) int {
	return max(0, min(m.cur-rows/2, len(m.rows)-rows))
}

func (m model) View() string {
	if m.width == 0 {
		return ""
	}
	lo := m.layout()
	out := []string{m.header(lo.W)}
	if lo.statsH > 0 {
		out = append(out, m.stats(lo.W, lo.statsH)...)
	}
	valW := lo.W - lo.listW
	list := box(m.listTitle(), m.listStatus(), m.listLines(lo.listW-2, lo.listRows), lo.listW, lo.bodyH, m.focus == focusList)
	val := box(m.valueTitle(), m.valueStatus(valW-2), m.valuePane(valW-2, lo.bodyH-2), valW, lo.bodyH, m.focus == focusValue)
	out = append(out, joinH(list, val)...)
	out = append(out, m.footer(lo.W))
	if len(out) > lo.H {
		out = out[:lo.H]
	}
	for i := range out {
		out[i] = paint(out[i], lo.W)
	}
	return strings.Join(out, "\n")
}

// ---- header and footer ----

func (m model) header(W int) string {
	left := chip("redis-top", cBlue) + " "
	if m.cfg.name != "" {
		left += sBold.Render(m.cfg.name) + "  "
	}
	left += sDim.Render(m.cfg.label)
	extra := ""
	if m.in.version != "" {
		extra = sDim.Render(fmt.Sprintf("  redis %s · %s · up %s", m.in.version, m.in.role, fmtDur(m.in.uptime)))
	}
	right := fg(cGreen).Render("●") + sDim.Render(" connected ")
	if m.inErr != nil {
		right = fg(cRed).Bold(true).Render("● offline ")
	}
	if ansi.StringWidth(left+extra+right) < W {
		left += extra
	}
	gap := W - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return ansi.Truncate(left, W, "…")
	}
	return left + strings.Repeat(" ", gap) + right
}

func hint(key, label string) string {
	return fg(cBlue).Bold(true).Render(key) + sDim.Render(" "+label)
}

func (m model) footer(W int) string {
	if m.editing {
		return " " + fg(cPurple).Bold(true).Render("MATCH ❯ ") + m.input + fg(cBlue).Render("█") + "   " +
			hint("enter", "apply") + "  " + hint("esc", "cancel") + "  " + hint("ctrl+u", "clear")
	}
	var hints []string
	if m.focus == focusValue {
		hints = []string{hint("↑↓", "scroll"), hint("pgup pgdn", "page"), hint("esc", "keys"), hint("r", "reload"), hint("t", "theme"), hint("q", "quit")}
	} else {
		hints = []string{hint("↑↓", "move"), hint("→", "open"), hint("←", "close"), hint("/", "match"), hint("r", "rescan"), hint("t", "theme"), hint("q", "quit")}
	}
	left := " " + strings.Join(hints, "  ")
	status := ""
	switch {
	case m.scanErr != nil:
		status = fg(cRed).Render("scan failed: " + shortErr(m.scanErr))
	case m.inErr != nil:
		status = fg(cRed).Render(shortErr(m.inErr))
	}
	gap := W - ansi.StringWidth(left) - ansi.StringWidth(status) - 1
	if gap < 1 {
		if status != "" {
			return " " + ansi.Truncate(status, W-1, "…")
		}
		return ansi.Truncate(left, W, "…")
	}
	return left + strings.Repeat(" ", gap) + status + " "
}

// ---- stats panels ----

// series takes the last n readings of a value, padding the start with NaN.
func (m model) series(n int, f func(prev, cur info) float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	h := m.hist
	for i := 0; i < n && i < len(h); i++ {
		cur := h[len(h)-1-i]
		prev := cur
		if len(h)-2-i >= 0 {
			prev = h[len(h)-2-i]
		}
		out[n-1-i] = f(prev, cur)
	}
	return out
}

func (m model) stats(W, h int) []string {
	widths := []int{W / 4, W / 4, W / 4, W - 3*(W/4)}
	chartH := h - 3
	in := m.in
	var panels [][]string

	// Operations per second.
	w := widths[0] - 2
	ops := m.series(w, func(_, c info) float64 { return float64(c.ops) })
	peak := maxOf(ops)
	panels = append(panels, box("ops/s", fg(cGreen).Bold(true).Render(fmtNum(float64(in.ops))),
		append(spark(ops, niceMax(peak, 10), chartH, cGreen),
			sDim.Render(fmt.Sprintf(" peak %s · %s cmds", fmtNum(peak), fmtNum(float64(in.commands))))), widths[0], h, false))

	// Memory. The scale follows what Redis uses, not maxmemory, so changes stay visible.
	w = widths[1] - 2
	mem := m.series(w, func(_, c info) float64 { return float64(c.memory) })
	limit := "no max"
	if in.maxmemory > 0 {
		limit = "max " + fmtBytes(in.maxmemory)
	}
	panels = append(panels, box("memory", fg(cBlue).Bold(true).Render(fmtBytes(in.memory)),
		append(spark(mem, niceMax(maxOf(mem)*1.1, 1<<20), chartH, cBlue),
			sDim.Render(fmt.Sprintf(" peak %s · %s", fmtBytes(in.peak), limit))), widths[1], h, false))

	// Misses per second: a hit rate near 100% hides its changes, misses show them.
	w = widths[2] - 2
	misses := m.series(w, func(p, c info) float64 {
		if c.at.Equal(p.at) {
			return math.NaN()
		}
		return float64(c.misses-p.misses) / c.at.Sub(p.at).Seconds()
	})
	rate := "–"
	if t := in.hits + in.misses; t > 0 {
		rate = fmt.Sprintf("%.1f%%", float64(in.hits)/float64(t)*100)
	}
	panels = append(panels, box("misses/s", fg(cYellow).Bold(true).Render(fmtNum(last(misses))),
		append(spark(misses, niceMax(maxOf(misses), 10), chartH, cYellow),
			sDim.Render(missDetail(rate, in.evicted))), widths[2], h, false))

	// Network traffic in and out.
	w = widths[3] - 2
	net := m.series(w, func(_, c info) float64 { return c.inKbps + c.outKbps })
	clients := fmtInt(in.clients) + " " + plural(in.clients, "client", "clients")
	panels = append(panels, box("network", fg(cPurple).Bold(true).Render(clients),
		append(spark(net, niceMax(maxOf(net), 1), chartH, cPurple),
			sDim.Render(fmt.Sprintf(" in %s/s · out %s/s", shortBytes(int64(in.inKbps*1024)), shortBytes(int64(in.outKbps*1024))))), widths[3], h, false))

	return joinH(panels...)
}

// spark draws values as bars, h rows tall, with no bar where a value is NaN.
func spark(vals []float64, top float64, h int, c lipgloss.Color) []string {
	blocks := []rune(" ▁▂▃▄▅▆▇█")
	rows := make([]string, h)
	for r := range h {
		var b strings.Builder
		level := h - 1 - r
		for _, v := range vals {
			if math.IsNaN(v) || top <= 0 {
				b.WriteRune(' ')
				continue
			}
			eighths := int(math.Round(math.Min(v/top, 1) * float64(h*8)))
			if v > 0 && eighths == 0 {
				eighths = 1 // keep any activity visible
			}
			b.WriteRune(blocks[max(0, min(8, eighths-level*8))])
		}
		rows[r] = fg(c).Render(b.String())
	}
	return rows
}

func missDetail(rate string, evicted int64) string {
	if evicted > 0 {
		return fmt.Sprintf(" hit rate %s · %s evicted", rate, fmtNum(float64(evicted)))
	}
	return " hit rate " + rate
}

// last is the newest value that isn't NaN.
func last(vals []float64) float64 {
	for i := len(vals) - 1; i >= 0; i-- {
		if !math.IsNaN(vals[i]) {
			return vals[i]
		}
	}
	return math.NaN()
}

func maxOf(vals []float64) float64 {
	top := 0.0
	for _, v := range vals {
		if !math.IsNaN(v) {
			top = math.Max(top, v)
		}
	}
	return top
}

func niceMax(v, floor float64) float64 {
	if math.IsNaN(v) || v < floor {
		v = floor
	}
	p := math.Pow(10, math.Floor(math.Log10(v)))
	for _, k := range []float64{1, 2, 5, 10} {
		if v <= k*p {
			return k * p
		}
	}
	return 10 * p
}

// ---- key tree ----

func (m model) listTitle() string {
	t := "keys"
	if m.pattern != "" && m.pattern != "*" {
		t += " " + fg(cPurple).Render(printable(m.pattern))
	}
	return t
}

func (m model) listStatus() string {
	n := fmtInt(int64(len(m.keys)))
	switch {
	case m.scanErr != nil:
		return fg(cRed).Render(n + " · error")
	case m.scanning:
		return fg(cYellow).Render(n + " · scanning…")
	case !m.done:
		return sDim.Render(n + " · more ↓")
	}
	return sDim.Render(n)
}

func (m model) listLines(inner, rows int) []string {
	if len(m.rows) == 0 {
		switch {
		case m.scanning:
			return []string{"", sDim.Render("  scanning…")}
		case m.scanErr != nil:
			return []string{"", fg(cRed).Render("  " + shortErr(m.scanErr))}
		default:
			return []string{"", sDim.Render("  no keys match")}
		}
	}
	const cols = 20 // " type   ttl   size "
	off := m.listOff(rows)
	var lines []string
	for i := off; i < len(m.rows) && i < off+rows; i++ {
		r := m.rows[i]
		indent := strings.Repeat("  ", r.depth)
		nameW := inner - cols - 1 // one space of margin on the left
		var plain, styled string
		if r.group {
			icon := "▸ "
			if m.expanded[r.name] {
				icon = "▾ "
			}
			label := ansi.Truncate(indent+icon+printable(r.label), nameW, "…")
			count := fmtInt(int64(r.count))
			pad := strings.Repeat(" ", max(1, inner-1-ansi.StringWidth(label)-len(count)-1))
			plain = " " + label + pad + count + " "
			styled = " " + sDim.Render(indent+icon) + sBold.Render(strings.TrimPrefix(label, indent+icon)) + pad + sDim.Render(count) + " "
		} else {
			label := ansi.Truncate(indent+"  "+printable(r.label), nameW, "…")
			pad := strings.Repeat(" ", max(1, nameW-ansi.StringWidth(label)))
			typ, ttl, size := m.columns(r.name)
			cells := fmt.Sprintf(" %-4s %6s %6s ", typ.text, ttl.text, size)
			plain = " " + label + pad + cells
			styled = " " + label + pad + " " + typ.style.Render(fmt.Sprintf("%-4s", typ.text)) + " " +
				ttl.style.Render(fmt.Sprintf("%6s", ttl.text)) + " " + sDim.Render(fmt.Sprintf("%6s", size)) + " "
		}
		if i == m.cur && r.id() == m.curID {
			st := sSel
			if m.focus != focusList {
				st = sSelDim
			}
			styled = st.Render(plain + strings.Repeat(" ", max(0, inner-ansi.StringWidth(plain))))
		}
		lines = append(lines, styled)
	}
	return lines
}

type cell struct {
	text  string
	style lipgloss.Style
}

// columns is a key's type, TTL and size for the list, or dots until they're read.
func (m model) columns(k string) (typ, ttl cell, size string) {
	v, ok := m.meta[k]
	if !ok {
		return cell{"·", sDim}, cell{"·", sDim}, "·"
	}
	typ = cell{typeShort(v.typ), fg(typeColor(v.typ))}
	ttl = cell{"—", sDim}
	if v.typ == "none" {
		return typ, ttl, ""
	}
	if v.pttl >= 0 {
		left := time.Duration(v.pttl)*time.Millisecond - time.Since(v.at)
		ttl = cell{shortDur(left), fg(cYellow)}
	}
	size = "?"
	if v.memory >= 0 {
		size = shortBytes(v.memory)
	}
	return typ, ttl, size
}

func typeColor(t string) lipgloss.Color {
	switch t {
	case "string":
		return cGreen
	case "hash":
		return cBlue
	case "list":
		return cCyan
	case "set":
		return cPurple
	case "zset":
		return cYellow
	case "stream":
		return cRed
	}
	return cDim
}

func typeShort(t string) string {
	switch t {
	case "string":
		return "str"
	case "stream":
		return "strm"
	case "none":
		return "gone"
	}
	if len(t) > 4 {
		return t[:4]
	}
	return t
}

// ---- value pane ----

func (m model) valueTitle() string {
	if m.cur < len(m.rows) && m.rows[m.cur].id() == m.curID && m.rows[m.cur].group {
		return printable(m.rows[m.cur].name) + "*"
	}
	if m.selected == "" {
		return "value"
	}
	return printable(m.selected)
}

func (m model) valueStatus(inner int) string {
	switch {
	case m.loading && (m.val == nil || m.val.key != m.selected):
		return fg(cYellow).Render("loading…")
	case m.loading:
		return fg(cYellow).Render("refreshing…")
	}
	if m.val != nil && m.val.key == m.selected {
		lo := m.layout()
		if n := len(m.valueBody(inner)); n > lo.valRows {
			return sDim.Render(fmt.Sprintf("%d–%d of %d", m.valOff+1, min(n, m.valOff+lo.valRows), n))
		}
	}
	return ""
}

// valuePane is the pane's content: a summary line, a rule, and a window of the body.
func (m model) valuePane(inner, rows int) []string {
	if m.cur < len(m.rows) && m.rows[m.cur].id() == m.curID && m.rows[m.cur].group {
		return m.groupPane(m.rows[m.cur], inner, rows)
	}
	switch {
	case m.selected == "":
		return nil
	case m.valErr != nil:
		return []string{"", fg(cRed).Render(" " + shortErr(m.valErr))}
	case m.val == nil || m.val.key != m.selected:
		return nil
	}
	v := m.val
	if v.typ == "none" {
		return []string{" " + chip("GONE", cDim) + sDim.Render("  this key no longer exists")}
	}
	parts := []string{}
	if v.encoding != "" {
		parts = append(parts, v.encoding)
	}
	if v.pttl >= 0 {
		left := time.Duration(v.pttl)*time.Millisecond - time.Since(v.at)
		parts = append(parts, fg(cYellow).Render("ttl "+fmtDur(max(0, left))))
	} else {
		parts = append(parts, "no expiry")
	}
	if v.memory >= 0 {
		parts = append(parts, fmtBytes(v.memory))
	}
	switch v.typ {
	case "string":
		parts = append(parts, fmtBytes(v.length))
	case "hash":
		parts = append(parts, fmtInt(v.length)+" "+plural(v.length, "field", "fields"))
	case "stream":
		parts = append(parts, fmtInt(v.length)+" "+plural(v.length, "entry", "entries"))
	default:
		parts = append(parts, fmtInt(v.length)+" "+plural(v.length, "member", "members"))
	}
	head := []string{
		" " + chip(strings.ToUpper(v.typ), typeColor(v.typ)) + "  " + sDim.Render(strings.Join(parts, sDim.Render(" · "))),
		sBorder.Render(" " + strings.Repeat("─", max(0, inner-2)) + " "),
	}
	body := m.valueBody(inner)
	off := min(m.valOff, max(0, len(body)-(rows-2)))
	return append(head, body[off:]...)
}

func (m model) groupPane(r row, inner, rows int) []string {
	lines := []string{
		" " + chip("GROUP", cDim) + "  " + sDim.Render(fmt.Sprintf("%s %s loaded under %s", fmtInt(int64(r.count)), plural(int64(r.count), "key", "keys"), printable(r.name))),
		sBorder.Render(" " + strings.Repeat("─", max(0, inner-2)) + " "),
	}
	first, _ := slices.BinarySearchFunc(m.keys, r.name, natCompare)
	for _, k := range m.keys[first:] {
		if !strings.HasPrefix(k, r.name) {
			break
		}
		if len(lines) >= rows-1 {
			lines = append(lines, sDim.Render(fmt.Sprintf(" … %s more", fmtInt(int64(r.count-(len(lines)-2))))))
			break
		}
		lines = append(lines, ansi.Truncate(" "+sDim.Render(printable(r.name))+printable(strings.TrimPrefix(k, r.name)), inner, "…"))
	}
	if !m.expanded[r.name] {
		lines = append(lines, "", " "+hint("→", "expand the group"))
	}
	return lines
}

// valueBody is everything below the summary line, which the pane scrolls through.
func (m model) valueBody(inner int) []string {
	v := m.val
	if v == nil {
		return nil
	}
	var lines []string
	switch v.typ {
	case "string":
		lines = stringLines(v.str, inner-2)
		for i := range lines {
			lines[i] = " " + lines[i]
		}
		if v.length > int64(len(v.str)) {
			lines = append(lines, "", sDim.Render(fmt.Sprintf(" showing the first %s of %s", fmtBytes(int64(len(v.str))), fmtBytes(v.length))))
		}
		return lines
	case "hash", "list", "zset":
		kw, color := 0, cBlue
		switch v.typ {
		case "list":
			color = cDim
		case "zset":
			color = cYellow
		}
		for _, it := range v.items {
			kw = max(kw, ansi.StringWidth(printable(it.k)))
		}
		kw = min(kw, inner/3)
		for _, it := range v.items {
			k := ansi.Truncate(printable(it.k), kw, "…")
			pad := strings.Repeat(" ", kw-ansi.StringWidth(k))
			if v.typ != "hash" {
				k, pad = pad+k, "" // numbers line up on the right
			}
			lines = append(lines, ansi.Truncate(" "+fg(color).Render(k)+pad+"  "+printable(it.v), inner, "…"))
		}
	case "set":
		for _, it := range v.items {
			lines = append(lines, ansi.Truncate(" "+sDim.Render("•")+" "+printable(it.k), inner, "…"))
		}
	case "stream":
		for _, it := range v.items {
			var fields []string
			for _, f := range strings.Split(it.v, " ") {
				k, val, _ := strings.Cut(f, "=")
				fields = append(fields, fg(cCyan).Render(printable(k))+sDim.Render("=")+printable(val))
			}
			lines = append(lines, ansi.Truncate(" "+sDim.Render(it.k)+"  "+strings.Join(fields, "  "), inner, "…"))
		}
	default:
		return []string{sDim.Render(" redis-top can't show " + v.typ + " values yet")}
	}
	if int64(len(v.items)) < v.length {
		lines = append(lines, "", sDim.Render(fmt.Sprintf(" showing %s of %s", fmtInt(int64(len(v.items))), fmtInt(v.length))))
	}
	return lines
}

// valueMaxOff is how far the value pane can scroll.
func (m model) valueMaxOff() int {
	lo := m.layout()
	return max(0, len(m.valueBody(lo.W-lo.listW-2))-lo.valRows)
}

var jsonToken = regexp.MustCompile(`"(?:[^"\\]|\\.)*"(\s*:)?|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null|[{}\[\],]`)

// stringLines shows JSON indented and coloured, text as wrapped lines, and anything else as a hex dump.
func stringLines(s string, w int) []string {
	var buf bytes.Buffer
	if t := strings.TrimSpace(s); (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) &&
		json.Indent(&buf, []byte(t), "", "  ") == nil {
		var lines []string
		for _, l := range strings.Split(buf.String(), "\n") {
			lines = append(lines, strings.Split(ansi.Hardwrap(colorJSON(printable(l)), w, true), "\n")...)
		}
		return lines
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

func colorJSON(line string) string {
	return jsonToken.ReplaceAllStringFunc(line, func(t string) string {
		switch {
		case strings.HasPrefix(t, `"`) && strings.HasSuffix(strings.TrimSpace(t), ":"):
			k := strings.TrimRight(strings.TrimSuffix(strings.TrimSpace(t), ":"), " ")
			return fg(cBlue).Render(k) + sDim.Render(":")
		case strings.HasPrefix(t, `"`):
			return fg(cGreen).Render(t)
		case t == "true" || t == "false" || t == "null":
			return fg(cPurple).Render(t)
		case strings.ContainsAny(t, "{}[],"):
			return sDim.Render(t)
		default:
			return fg(cYellow).Render(t)
		}
	})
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
		lines = append(lines, sDim.Render(fmt.Sprintf("%08x", i))+"  "+hex.String()+" "+fg(cCyan).Render(text.String()))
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
		n, width := 0, 0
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

// ---- boxes ----

// box draws a rounded border with a title on the left and a status on the right.
// A focused box has a coloured border.
func box(title, status string, body []string, w, height int, focused bool) []string {
	inner := w - 2
	border := sBorder
	if focused {
		border = fg(cBlue)
	}
	title = ansi.Truncate(title, max(0, inner-4-ansi.StringWidth(status)), "…")
	top := border.Render("╭─ ") + sBold.Render(title) + " "
	fill := inner - 3 - ansi.StringWidth(title)
	if status != "" {
		fill -= ansi.StringWidth(status) + 3
		top += border.Render(strings.Repeat("─", max(0, fill))) + " " + status + " " + border.Render("─╮")
	} else {
		top += border.Render(strings.Repeat("─", max(0, fill)) + "╮")
	}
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

// ---- formatting ----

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

func fmtNum(v float64) string {
	switch {
	case math.IsNaN(v):
		return "–"
	case v >= 1e9:
		return fmt.Sprintf("%.1fG", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e4:
		return fmt.Sprintf("%.1fk", v/1e3)
	default:
		return fmtInt(int64(math.Round(v)))
	}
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

// shortBytes fits a size in six columns.
func shortBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1fK", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	}
}

// shortDur fits a TTL in six columns.
func shortDur(d time.Duration) string {
	switch {
	case d <= 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours())/24)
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
