package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeBackend records requests instead of sending them, so a test decides when Redis answers
// each one and in which order the replies arrive.
type request struct {
	kind    string // "scan", "value" or "after"
	gen     int
	cursor  string
	pattern string
	seq     int
	key     string
	msg     tea.Msg
}

type fakeBackend struct{ reqs *[]request }

func (f fakeBackend) scan(gen int, cursor, pattern string) tea.Cmd {
	*f.reqs = append(*f.reqs, request{kind: "scan", gen: gen, cursor: cursor, pattern: pattern})
	return nil
}

func (f fakeBackend) value(seq int, key string) tea.Cmd {
	*f.reqs = append(*f.reqs, request{kind: "value", seq: seq, key: key})
	return nil
}

func (f fakeBackend) info() tea.Cmd { return nil }

func (f fakeBackend) after(_ time.Duration, msg tea.Msg) tea.Cmd {
	*f.reqs = append(*f.reqs, request{kind: "after", msg: msg})
	return nil
}

// fakeRedis follows the spec: keys sit in fixed slots, and SCAN visits one slot per step.
// A step returns every key in its slot and may repeat keys from slots it already visited.
// A string's value is "version@clock", where clock is when Redis read it.
type fakeRedis struct {
	keys  []string
	slots int
	db    map[string]int
	clock int
}

func (r *fakeRedis) slot(k string) int { return slices.Index(r.keys, k) % r.slots }

func (r *fakeRedis) present() map[string]bool {
	out := map[string]bool{}
	for k := range r.db {
		out[k] = true
	}
	return out
}

func (r *fakeRedis) serve(q request, rng *rand.Rand) tea.Msg {
	switch q.kind {
	case "scan":
		s, _ := strconv.Atoi(q.cursor)
		var keys []string
		for _, k := range r.keys {
			if _, ok := r.db[k]; !ok {
				continue
			}
			if r.slot(k) == s || (r.slot(k) < s && rng.IntN(3) == 0) {
				keys = append(keys, k)
			}
		}
		next := strconv.Itoa(s + 1)
		if s+1 == r.slots {
			next = "0"
		}
		return scanMsg{gen: q.gen, next: next, keys: keys}
	case "value":
		v := value{key: q.key, typ: "none", pttl: -1, str: fmt.Sprintf("@%d", r.clock)}
		if ver, ok := r.db[q.key]; ok {
			v.typ, v.str = "string", fmt.Sprintf("%d@%d", ver, r.clock)
		}
		return valueMsg{seq: q.seq, val: v}
	default:
		return q.msg
	}
}

func readAt(v *value) int {
	n, _ := strconv.Atoi(v.str[strings.Index(v.str, "@")+1:])
	return n
}

func key(s string) tea.KeyMsg {
	switch s {
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	case "home":
		return tea.KeyMsg{Type: tea.KeyHome}
	case "end":
		return tea.KeyMsg{Type: tea.KeyEnd}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func newTestModel(reqs *[]request) model {
	m := newModel(fakeBackend{reqs}, config{})
	m.width, m.height = 100, 20
	return m
}

func update(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, _ := m.Update(msg)
	return next.(model)
}

// take removes and returns the first recorded request of a kind.
func take(t *testing.T, reqs *[]request, kind string) request {
	t.Helper()
	for i, q := range *reqs {
		if q.kind == kind {
			*reqs = slices.Delete(*reqs, i, i+1)
			return q
		}
	}
	t.Fatalf("no %s request in %v", kind, *reqs)
	return request{}
}

// The three tests below replay the counterexamples TLC finds with one safeguard switched off.

func TestStaleValueReplyIsDropped(t *testing.T) { // spec config MC_noseq
	var reqs []request
	m := newTestModel(&reqs)
	m.Init()
	scan := take(t, &reqs, "scan")
	m = update(t, m, scanMsg{gen: scan.gen, next: "0", keys: []string{"a"}})
	m = update(t, m, take(t, &reqs, "after").msg)
	first := take(t, &reqs, "value")

	m = update(t, m, key("r")) // a changed, so the user reloads it
	m = update(t, m, take(t, &reqs, "after").msg)
	second := take(t, &reqs, "value")

	m = update(t, m, valueMsg{seq: second.seq, val: value{key: "a", typ: "string", str: "new"}})
	m = update(t, m, valueMsg{seq: first.seq, val: value{key: "a", typ: "string", str: "old"}})
	if m.val == nil || m.val.str != "new" {
		t.Fatalf("the pane shows %+v; the late reply to the first read replaced the newer value", m.val)
	}
}

func TestReplyFromRestartedScanIsDropped(t *testing.T) { // spec config MC_nogen
	var reqs []request
	m := newTestModel(&reqs)
	m.Init()
	old := take(t, &reqs, "scan")
	m = update(t, m, key("r"))
	m = update(t, m, scanMsg{gen: old.gen, next: "0", keys: []string{"deleted-before-rescan"}})
	if len(m.keys) != 0 || m.done {
		t.Fatalf("a reply from the old scan changed the new one: keys %v, done %v", m.keys, m.done)
	}
}

func TestRepeatedScanKeysAreListedOnce(t *testing.T) { // spec config MC_nodedupe
	var reqs []request
	m := newTestModel(&reqs)
	m.Init()
	scan := take(t, &reqs, "scan")
	m = update(t, m, scanMsg{gen: scan.gen, next: "7", keys: []string{"a", "b"}})
	scan = take(t, &reqs, "scan")
	m = update(t, m, scanMsg{gen: scan.gen, next: "0", keys: []string{"c", "a"}})
	if !slices.Equal(m.keys, []string{"a", "b", "c"}) {
		t.Fatalf("keys %v", m.keys)
	}
}

func TestNewPatternDropsReadInFlight(t *testing.T) {
	var reqs []request
	m := newTestModel(&reqs)
	m.Init()
	scan := take(t, &reqs, "scan")
	m = update(t, m, scanMsg{gen: scan.gen, next: "0", keys: []string{"a"}})
	m = update(t, m, take(t, &reqs, "after").msg)
	read := take(t, &reqs, "value")

	m = update(t, m, key("/"))
	m = update(t, m, key("b*"))
	m = update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m = update(t, m, valueMsg{seq: read.seq, val: value{key: "a", typ: "string"}})
	if m.val != nil || m.selected != "" {
		t.Fatalf("after a new pattern the pane shows %+v for selection %q", m.val, m.selected)
	}
}

// TestSimulatedSessions runs the spec as a randomized simulation over the real Update code.
// Each step either changes Redis, presses a key, lets Redis answer a request, or delivers a
// reply, in random order. After every step it checks the spec's invariants. Then it stops
// changes, rescans, and checks that the list and value pane settle on what Redis holds.
func TestSimulatedSessions(t *testing.T) {
	runs := 3000
	if testing.Short() {
		runs = 300
	}
	for seed := range runs {
		simulate(t, uint64(seed))
	}
}

func simulate(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 1))
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d: "+format, append([]any{seed}, args...)...)
	}
	r := &fakeRedis{keys: []string{"a", "b", "c", "d", "e", "f"}, slots: 3, db: map[string]int{}}
	for _, k := range r.keys {
		if rng.IntN(2) == 0 {
			r.db[k] = 1
		}
	}
	r.clock = 1

	var reqs []request
	var replies []tea.Msg
	m := newTestModel(&reqs)
	m.page = 1 + rng.IntN(4) // pause and resume the scan often
	m.want = m.page
	m.Init()

	gen, seq := m.gen, m.seq
	stable, seen := r.present(), r.present()
	selClock := 0
	check := func() {
		t.Helper()
		if m.gen != gen { // the user rescanned
			gen, stable, seen = m.gen, r.present(), r.present()
		}
		if m.seq != seq { // a new value request
			seq, selClock = m.seq, r.clock
		}
		if !slices.IsSorted(m.keys) || len(slices.Compact(slices.Clone(m.keys))) != len(m.keys) {
			fail("NoDuplicates: keys %v", m.keys)
		}
		listed := map[string]bool{}
		for _, k := range m.keys {
			listed[k] = true
			if !seen[k] {
				fail("ScanSound: %q is listed but didn't exist during this scan", k)
			}
		}
		if m.done {
			for k := range stable {
				if !listed[k] {
					fail("ScanComplete: %q existed for the whole scan but isn't listed: %v", k, m.keys)
				}
			}
		}
		if !m.loading && m.val != nil {
			if m.val.key != m.selected {
				fail("ShowsSelection: pane shows %q, selected %q", m.val.key, m.selected)
			}
			if readAt(m.val) < selClock {
				fail("FreshValue: value read at %d, selected at %d", readAt(m.val), selClock)
			}
		}
	}
	serve := func() {
		i := rng.IntN(len(reqs))
		q := reqs[i]
		reqs = slices.Delete(reqs, i, i+1)
		replies = append(replies, r.serve(q, rng))
	}
	deliver := func() {
		i := rng.IntN(len(replies))
		msg := replies[i]
		replies = slices.Delete(replies, i, i+1)
		m = update(t, m, msg)
	}
	drain := func() {
		for len(reqs)+len(replies) > 0 {
			if len(replies) == 0 || (len(reqs) > 0 && rng.IntN(2) == 0) {
				serve()
			} else {
				deliver()
			}
			check()
		}
	}

	presses := []string{"down", "down", "up", "pgdown", "home", "end", "r"}
	env, user := 3+rng.IntN(5), 3+rng.IntN(5)
	for env+user+len(reqs)+len(replies) > 0 {
		switch n := rng.IntN(4); {
		case n == 0 && env > 0:
			env--
			r.clock++
			k := r.keys[rng.IntN(len(r.keys))]
			if _, ok := r.db[k]; ok && rng.IntN(2) == 0 {
				delete(r.db, k)
				delete(stable, k)
			} else {
				r.db[k] = r.clock
				seen[k] = true
			}
		case n == 1 && user > 0:
			user--
			m = update(t, m, key(presses[rng.IntN(len(presses))]))
		case n == 2 && len(reqs) > 0:
			serve()
		case n == 3 && len(replies) > 0:
			deliver()
		}
		check()
	}

	// Redis stops changing. A rescan, read to the end, must list exactly the keys that exist,
	// and the pane must show the selected key's current value.
	m = update(t, m, key("r"))
	check()
	drain()
	for i := 0; !m.done; i++ {
		if i > 100 {
			fail("the scan never finished: %d keys, scanning %v", len(m.keys), m.scanning)
		}
		m = update(t, m, key("end"))
		check()
		drain()
	}
	var want []string
	for k := range r.db {
		want = append(want, k)
	}
	slices.Sort(want)
	if !slices.Equal(m.keys, want) {
		fail("after the final scan the list is %v, Redis has %v", m.keys, want)
	}
	if m.loading {
		fail("ValueArrives: the pane is still loading")
	}
	if m.selected != "" {
		if m.val == nil {
			fail("no value for %q", m.selected)
		}
		ver, ok := r.db[m.selected]
		if got := m.val.str[:strings.Index(m.val.str, "@")]; ok && got != strconv.Itoa(ver) {
			fail("pane shows version %s of %q, Redis has %d", got, m.selected, ver)
		}
	}
}
