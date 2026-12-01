package main

import (
	"context"
	"sort"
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
	pageKeys = 10_000                // keys to load before the scan pauses
	debounce = 80 * time.Millisecond // wait this long after a move before reading the value
	infoTick = 2 * time.Second       // how often the header refreshes
	timeout  = 10 * time.Second      // per Redis request
)

// backend runs Redis requests. redisBackend sends them; the tests record them instead and
// decide when Redis answers and in which order the replies arrive.
type backend interface {
	scan(gen int, cursor, pattern string) tea.Cmd
	value(seq int, key string) tea.Cmd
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
	infoMsg struct {
		info info
		err  error
	}
	readMsg  struct{ seq int } // the debounce after a move is over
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

type model struct {
	be  backend
	cfg config

	// Key list.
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

	// Selection. selected survives rescans; sel is its row, or where it would be.
	selected string
	sel      int

	// Value pane.
	seq     int
	loading bool
	val     *value
	valErr  error
	valOff  int
	focus   int

	in      info
	inErr   error
	editing bool // typing a MATCH pattern
	input   string

	theme         int
	width, height int
	start         tea.Cmd // the first scan, which Init returns
}

func newModel(be backend, cfg config) model {
	m := model{be: be, cfg: cfg, pattern: cfg.pattern, page: pageKeys}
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
	m.sel = 0
	m.scanning = true
	return m.be.scan(m.gen, m.cursor, m.pattern)
}

// more resumes a paused scan when the selection nears the end of the list.
func (m *model) more() tea.Cmd {
	if m.done || m.scanning || m.scanErr != nil || m.sel < len(m.keys)-m.page/10-1 {
		return nil
	}
	m.want = len(m.keys) + m.page
	m.scanning = true
	return m.be.scan(m.gen, m.cursor, m.pattern)
}

// read asks for the selected key's value after the debounce, so holding an arrow key
// doesn't send a read for every key it passes.
func (m *model) read(wait time.Duration) tea.Cmd {
	m.seq++
	m.loading = true
	return m.be.after(wait, readMsg{m.seq})
}

func (m *model) selectRow(row int) tea.Cmd {
	if len(m.keys) == 0 {
		return nil
	}
	m.sel = max(0, min(len(m.keys)-1, row))
	cmds := []tea.Cmd{m.more()}
	if k := m.keys[m.sel]; k != m.selected {
		m.selected = k
		m.valOff = 0
		cmds = append(cmds, m.read(debounce))
	}
	return tea.Batch(cmds...)
}

// addKeys inserts new keys in sorted order and keeps the selection on the same key.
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
		sort.Strings(m.keys)
	}
	if m.selected != "" {
		m.sel = sort.SearchStrings(m.keys, m.selected)
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height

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
		var cmds []tea.Cmd
		if m.cursor == "0" {
			m.done = true
		} else if len(m.keys) < m.want {
			m.scanning = true
			cmds = append(cmds, m.be.scan(m.gen, m.cursor, m.pattern))
		}
		if m.selected == "" && len(m.keys) > 0 {
			cmds = append(cmds, m.selectRow(0))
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
		}

	case infoMsg:
		m.in, m.inErr = msg.info, msg.err
		return m, m.be.after(infoTick, infoTime{})

	case infoTime:
		return m, m.be.info()
	}
	return m, nil
}

func (m model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	page := max(1, m.height-6)
	if m.focus == focusValue {
		switch msg.String() {
		case "up", "k":
			m.valOff = max(0, m.valOff-1)
		case "down", "j":
			m.valOff = min(m.valOff+1, m.valueMaxOff())
		case "pgup":
			m.valOff = max(0, m.valOff-page)
		case "pgdown":
			m.valOff = min(m.valOff+page, m.valueMaxOff())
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
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		return m, m.selectRow(m.sel - 1)
	case "down", "j":
		return m, m.selectRow(m.sel + 1)
	case "pgup":
		return m, m.selectRow(m.sel - page)
	case "pgdown":
		return m, m.selectRow(m.sel + page)
	case "home", "g":
		return m, m.selectRow(0)
	case "end", "G":
		return m, m.selectRow(len(m.keys) - 1)
	case "enter", "right", "l", "tab":
		if m.val != nil {
			m.focus = focusValue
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

// clearSelection empties the value pane. The seq bump drops the reply to a read still in flight.
func (m *model) clearSelection() {
	m.selected = ""
	m.seq++
	m.loading = false
	m.val, m.valErr = nil, nil
	m.focus = focusList
}

func (m *model) nextTheme() {
	m.theme = (m.theme + 1) % len(themes)
	applyTheme(themes[m.theme])
	saveTheme(m.theme)
}
