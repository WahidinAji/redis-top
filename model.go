package main

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The key list and value pane follow spec/RedisTop.tla. Replies arrive in any order, so:
//   - every scan request carries the scan's number, gen, and replies from an older scan are
//     dropped (CheckGen in the spec);
//   - keys already in the list are skipped, because SCAN can return a key twice (Dedupe);
//   - every value request carries a sequence number, and only the reply to the latest one is
//     shown (CheckSeq). Matching on the key name isn't enough: select a key, it changes, press
//     r, and the first reply can arrive last.

const (
	pageKeys = 10_000                 // keys to load before the scan pauses
	debounce = 80 * time.Millisecond  // wait this long after a move before reading the value
	metaWait = 150 * time.Millisecond // and this long before reading the visible rows' details
	metaAge  = 10 * time.Second       // read a row's details again after this long
	infoTick = time.Second            // how often the stats refresh
	keepHist = 300                    // stats samples to keep
	timeout  = 10 * time.Second       // per Redis request
)

// backend runs Redis requests. redisBackend sends them; the tests record them instead and
// decide when Redis answers and in which order the replies arrive.
type backend interface {
	scan(gen int, cursor, pattern string) tea.Cmd
	value(seq int, key string) tea.Cmd
	meta(keys []string) tea.Cmd
	info() tea.Cmd
	after(d time.Duration, msg tea.Msg) tea.Cmd
}

type (
	scanMsg struct {
		gen  int
		next string
		keys []string
		err  error
	}
	valueMsg struct {
		seq int
		val value
		err error
	}
	metaMsg map[string]meta
	infoMsg struct {
		info info
		err  error
	}
	readMsg  struct{ seq int } // the debounce after a move is over
	metaTime struct{ seq int }
	infoTime struct{}
)

type redisBackend struct{ r reader }

func (b redisBackend) scan(gen int, cursor, pattern string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		next, keys, err := b.r.scanPage(ctx, cursor, pattern)
		return scanMsg{gen, next, keys, err}
	}
}

func (b redisBackend) value(seq int, key string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		v, err := b.r.readValue(ctx, key)
		return valueMsg{seq, v, err}
	}
}

func (b redisBackend) meta(keys []string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return metaMsg(b.r.readMeta(ctx, keys))
	}
}

func (b redisBackend) info() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		in, err := b.r.readInfo(ctx)
		return infoMsg{in, err}
	}
}

func (redisBackend) after(d time.Duration, msg tea.Msg) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

const (
	focusList = iota
	focusValue
)

// A row is one line of the key tree: a group of keys that share a prefix, or a key.
type row struct {
	group bool
	name  string // the group's prefix, ending in the delimiter, or the key
	label string // the part after the parent group's prefix
	depth int
	count int // keys in a group
}

func (r row) id() string {
	if r.group {
		return "g" + r.name
	}
	return "k" + r.name
}

type model struct {
	be  backend
	cfg config

	// Keys, sorted, and the scan that finds them.
	pattern  string
	gen      int
	cursor   string // the next SCAN cursor
	scanning bool   // a scan request is in flight
	done     bool   // the cursor came back to 0
	want     int    // keep scanning until the list has this many keys
	page     int    // keys to add each time the scan resumes
	keys     []string
	index    map[string]bool
	scanErr  error

	// The tree over keys. cur is the cursor's row; curID keeps it on the same row when rows
	// move. selected is the key under the cursor, or "" on a group.
	expanded map[string]bool
	rows     []row
	cur      int
	curID    string
	selected string

	// Value pane.
	seq     int
	loading bool
	val     *value
	valErr  error
	valOff  int
	focus   int

	// Type, TTL and size of the rows on screen.
	meta    map[string]meta
	metaSeq int

	in      info
	inErr   error
	hist    []info
	editing bool // typing a MATCH pattern
	input   string

	theme         int
	width, height int
	start         tea.Cmd // the first scan, which Init returns
}

func newModel(be backend, cfg config) model {
	m := model{be: be, cfg: cfg, pattern: cfg.pattern, page: pageKeys,
		expanded: map[string]bool{}, meta: map[string]meta{}}
	if m.cfg.delim == "" {
		m.cfg.delim = ":"
	}
	m.start = m.rescan()
	return m
}

// Init can't change the model, so newModel already started the first scan.
func (m model) Init() tea.Cmd {
	return tea.Batch(m.start, m.be.info())
}

// rescan starts a new scan. Replies from the old one are dropped when they arrive.
func (m *model) rescan() tea.Cmd {
	m.gen++
	m.cursor = "0"
	m.done = false
	m.scanErr = nil
	m.keys = nil
	m.index = map[string]bool{}
	m.want = m.page
	m.scanning = true
	m.rebuild()
	return m.be.scan(m.gen, m.cursor, m.pattern)
}

// more resumes a paused scan when the cursor nears the end of the list.
func (m *model) more() tea.Cmd {
	if m.done || m.scanning || m.scanErr != nil || m.cur < len(m.rows)-m.page/10-1 {
		return nil
	}
	m.want = len(m.keys) + m.page
	m.scanning = true
	return m.be.scan(m.gen, m.cursor, m.pattern)
}

// read asks for the selected key's value after a pause, so holding an arrow key
// doesn't send a read for every key it passes.
func (m *model) read(wait time.Duration) tea.Cmd {
	m.seq++
	m.loading = true
	return m.be.after(wait, readMsg{m.seq})
}

// clearSelection empties the value pane. The seq bump drops the reply to a read still in flight.
func (m *model) clearSelection() {
	m.selected = ""
	m.seq++
	m.loading = false
	m.val, m.valErr = nil, nil
	m.focus = focusList
}

// rebuild recomputes the tree's rows and finds the cursor's row again.
func (m *model) rebuild() {
	m.rows = m.rows[:0]
	m.build(0, len(m.keys), "", 0)
	for i, r := range m.rows {
		if r.id() == m.curID {
			m.cur = i
			return
		}
	}
	// A new key can fold the cursor's key into a group. Open the groups around it.
	if key, ok := strings.CutPrefix(m.curID, "k"); ok && m.index[key] {
		opened := false
		for i := strings.Index(key, m.cfg.delim); i >= 0; {
			p := key[:i+len(m.cfg.delim)]
			if !m.expanded[p] {
				m.expanded[p], opened = true, true
			}
			j := strings.Index(key[i+len(m.cfg.delim):], m.cfg.delim)
			if j < 0 {
				break
			}
			i += len(m.cfg.delim) + j
		}
		if opened {
			m.rebuild()
			return
		}
	}
	m.cur = max(0, min(m.cur, len(m.rows)-1))
}

// build adds rows for keys[lo:hi], which all start with prefix. Sorted keys with a common
// prefix that ends in the delimiter are next to each other, so each group is one run of keys.
// natCompare keeps that true: it only changes how runs of digits compare.
func (m *model) build(lo, hi int, prefix string, depth int) {
	d := m.cfg.delim
	for i := lo; i < hi; {
		rest := m.keys[i][len(prefix):]
		j := strings.Index(rest, d)
		if j < 0 {
			m.rows = append(m.rows, row{name: m.keys[i], label: rest, depth: depth})
			i++
			continue
		}
		seg := prefix + rest[:j+len(d)]
		end := i + sort.Search(hi-i, func(x int) bool { return !strings.HasPrefix(m.keys[i+x], seg) })
		if end-i == 1 { // a group of one is just the key
			m.rows = append(m.rows, row{name: m.keys[i], label: rest, depth: depth})
			i++
			continue
		}
		// When every key in the group continues with the same segment, one row covers both
		// levels: cache:product: instead of cache: holding only product:.
		for {
			tail := m.keys[i][len(seg):]
			k := strings.Index(tail, d)
			if k < 0 || !strings.HasPrefix(m.keys[end-1], seg+tail[:k+len(d)]) {
				break
			}
			seg += tail[:k+len(d)]
		}
		m.rows = append(m.rows, row{group: true, name: seg, label: seg[len(prefix):], depth: depth, count: end - i})
		if m.expanded[seg] {
			m.build(i, end, seg, depth+1)
		}
		i = end
	}
}

// moveTo puts the cursor on a row, reading the key's value or clearing the pane for a group.
func (m *model) moveTo(i int) tea.Cmd {
	if len(m.rows) == 0 {
		return nil
	}
	m.cur = max(0, min(len(m.rows)-1, i))
	r := m.rows[m.cur]
	m.curID = r.id()
	cmds := []tea.Cmd{m.more(), m.metaSoon()}
	switch {
	case r.group && m.selected != "":
		m.clearSelection()
	case !r.group && r.name != m.selected:
		m.selected = r.name
		m.valOff = 0
		cmds = append(cmds, m.read(debounce))
	}
	return tea.Batch(cmds...)
}

// metaSoon reads the visible rows' details once the cursor rests.
func (m *model) metaSoon() tea.Cmd {
	m.metaSeq++
	return m.be.after(metaWait, metaTime{m.metaSeq})
}

// addKeys inserts new keys in sorted order and keeps the cursor on the same row.
func (m *model) addKeys(keys []string) {
	added := false
	for _, k := range keys {
		if !m.index[k] {
			m.index[k] = true
			m.keys = append(m.keys, k)
			added = true
		}
	}
	if added {
		slices.SortFunc(m.keys, natCompare)
		m.rebuild()
	}
}

// natCompare orders runs of digits by their value, so user:2 comes before user:10.
// Equal values with different leading zeros fall back to comparing the text.
func natCompare(a, b string) int {
	for a != "" && b != "" {
		ca, cb := chunk(a), chunk(b)
		if isDigit(ca[0]) && isDigit(cb[0]) {
			na, nb := strings.TrimLeft(ca, "0"), strings.TrimLeft(cb, "0")
			if c := len(na) - len(nb); c != 0 {
				return c
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
		}
		if c := strings.Compare(ca, cb); c != 0 {
			return c
		}
		a, b = a[len(ca):], b[len(cb):]
	}
	return len(a) - len(b)
}

// chunk is the leading run of digits or of other bytes.
func chunk(s string) string {
	d := isDigit(s[0])
	i := 1
	for i < len(s) && isDigit(s[i]) == d {
		i++
	}
	return s[:i]
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, m.metaSoon()

	case tea.KeyMsg:
		if m.editing {
			return m.editKey(msg)
		}
		return m.key(msg)

	case scanMsg:
		if msg.gen != m.gen {
			return m, nil // from a scan the user restarted
		}
		m.scanning = false
		if msg.err != nil {
			m.scanErr = msg.err
			return m, nil
		}
		m.addKeys(msg.keys)
		m.cursor = msg.next
		cmds := []tea.Cmd{m.metaSoon()}
		if m.cursor == "0" {
			m.done = true
		} else if len(m.keys) < m.want {
			m.scanning = true
			cmds = append(cmds, m.be.scan(m.gen, m.cursor, m.pattern))
		}
		if m.curID == "" && len(m.rows) > 0 {
			cmds = append(cmds, m.moveTo(0))
		}
		return m, tea.Batch(cmds...)

	case readMsg:
		if msg.seq == m.seq {
			return m, m.be.value(m.seq, m.selected)
		}

	case valueMsg:
		if msg.seq != m.seq {
			return m, nil // answers an older request
		}
		m.loading = false
		m.val, m.valErr = nil, msg.err
		if msg.err == nil {
			v := msg.val
			m.val = &v
			m.setMeta(v.key, meta{typ: v.typ, pttl: v.pttl, memory: v.memory, at: v.at})
		}

	case metaTime:
		if msg.seq == m.metaSeq {
			if keys := m.staleRows(); len(keys) > 0 {
				return m, m.be.meta(keys)
			}
		}

	case metaMsg:
		for k, v := range msg {
			m.setMeta(k, v)
		}

	case infoMsg:
		m.inErr = msg.err
		if msg.err == nil {
			m.in = msg.info
			m.hist = append(m.hist, msg.info)
			if len(m.hist) > keepHist {
				m.hist = m.hist[len(m.hist)-keepHist:]
			}
		}
		return m, m.be.after(infoTick, infoTime{})

	case infoTime:
		return m, m.be.info()
	}
	return m, nil
}

// setMeta keeps the newest reading of a key's details; replies can arrive out of order.
func (m *model) setMeta(k string, v meta) {
	if old, ok := m.meta[k]; !ok || !v.at.Before(old.at) {
		m.meta[k] = v
	}
}

// staleRows lists the keys on screen whose details are missing or old.
func (m model) staleRows() []string {
	var keys []string
	lo := m.layout()
	off := m.listOff(lo.listRows)
	for i := off; i < len(m.rows) && i < off+lo.listRows; i++ {
		r := m.rows[i]
		if v, ok := m.meta[r.name]; !r.group && (!ok || time.Since(v.at) > metaAge) {
			keys = append(keys, r.name)
		}
	}
	return keys
}

func (m model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	lo := m.layout()
	if m.focus == focusValue {
		page := max(1, lo.valRows-1)
		switch msg.String() {
		case "up", "k":
			m.valOff = max(0, m.valOff-1)
		case "down", "j":
			m.valOff = min(m.valOff+1, m.valueMaxOff())
		case "pgup":
			m.valOff = max(0, m.valOff-page)
		case "pgdown", " ":
			m.valOff = min(m.valOff+page, m.valueMaxOff())
		case "home", "g":
			m.valOff = 0
		case "end", "G":
			m.valOff = m.valueMaxOff()
		case "esc", "left", "h", "tab":
			m.focus = focusList
		case "q", "ctrl+c":
			return m, tea.Quit
		case "r":
			return m, m.read(0)
		case "t":
			m.nextTheme()
		}
		return m, nil
	}
	page := max(1, lo.listRows-1)
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		return m, m.moveTo(m.cur - 1)
	case "down", "j":
		return m, m.moveTo(m.cur + 1)
	case "pgup":
		return m, m.moveTo(m.cur - page)
	case "pgdown":
		return m, m.moveTo(m.cur + page)
	case "home", "g":
		return m, m.moveTo(0)
	case "end", "G":
		return m, m.moveTo(len(m.rows) - 1)
	case "right", "l", "enter", "tab":
		if m.cur < len(m.rows) && m.rows[m.cur].group {
			m.expanded[m.rows[m.cur].name] = !m.expanded[m.rows[m.cur].name] || msg.String() == "right"
			m.rebuild()
			return m, m.metaSoon()
		}
		if m.val != nil && m.val.key == m.selected {
			m.focus = focusValue
		}
	case "left", "h":
		if m.cur >= len(m.rows) {
			return m, nil
		}
		r := m.rows[m.cur]
		if r.group && m.expanded[r.name] {
			delete(m.expanded, r.name)
			m.rebuild()
			return m, m.metaSoon()
		}
		for i := m.cur - 1; i >= 0 && r.depth > 0; i-- { // go to the parent group
			if m.rows[i].group && m.rows[i].depth == r.depth-1 {
				return m, m.moveTo(i)
			}
		}
	case "/":
		m.editing, m.input = true, m.pattern
	case "r":
		cmds := []tea.Cmd{m.rescan()}
		if m.selected != "" {
			cmds = append(cmds, m.read(0))
		}
		return m, tea.Batch(cmds...)
	case "t":
		m.nextTheme()
	}
	return m, nil
}

func (m model) editKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		m.editing = false
		m.pattern = m.input
		m.clearSelection()
		m.curID = ""
		return m, m.rescan()
	case tea.KeyEsc:
		m.editing = false
	case tea.KeyBackspace:
		if r := []rune(m.input); len(r) > 0 {
			m.input = string(r[:len(r)-1])
		}
	case tea.KeyCtrlU:
		m.input = ""
	case tea.KeyRunes, tea.KeySpace:
		m.input += string(msg.Runes)
	case tea.KeyCtrlC:
		return m, tea.Quit
	}
	return m, nil
}

func (m *model) nextTheme() {
	m.theme = (m.theme + 1) % len(themes)
	applyTheme(themes[m.theme])
	saveTheme(m.theme)
}
