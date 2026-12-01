package main

import (
	"bufio"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/redis/go-redis/v9"
)

// testRedis returns the address of an empty Redis. It starts a throwaway container, or uses
// $REDIS_TEST_ADDR, which the tests flush, so never point it at a Redis with data you need.
func testRedis(t *testing.T) string {
	t.Helper()
	if addr := os.Getenv("REDIS_TEST_ADDR"); addr != "" {
		c := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2})
		defer c.Close()
		if err := c.FlushAll(context.Background()).Err(); err != nil {
			t.Fatal(err)
		}
		return addr
	}
	if testing.Short() {
		t.Skip("needs Redis: set REDIS_TEST_ADDR or run without -short to start a container")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("needs Redis: set REDIS_TEST_ADDR or install Docker")
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "-p", "127.0.0.1::6379", "redis:7-bookworm").CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", id).Run() })
	out, err = exec.Command("docker", "port", id, "6379/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	addr := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	c := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2})
	defer c.Close()
	for i := 0; c.Ping(context.Background()).Err() != nil; i++ {
		if i > 100 {
			t.Fatal("Redis didn't start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return addr
}

func testReader(addr string) reader {
	return reader{redis.NewClient(&redis.Options{Addr: addr, Protocol: 2, DisableIdentity: true, PoolSize: 4})}
}

// commandFlags returns the flags Redis's COMMAND INFO lists for a command such as "get" or
// "object|encoding", or nil when Redis doesn't know it.
func commandFlags(t *testing.T, c *redis.Client, name string) []string {
	t.Helper()
	res, err := c.Do(context.Background(), "command", "info", name).Slice()
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0] == nil {
		return nil
	}
	flags, err := stringList(res[0].([]any)[2])
	if err != nil {
		t.Fatal(err)
	}
	return flags
}

func TestAllowedCommandsDontWrite(t *testing.T) {
	c := redis.NewClient(&redis.Options{Addr: testRedis(t), Protocol: 2})
	defer c.Close()
	for name := range readCommands {
		flags := commandFlags(t, c, name)
		if flags == nil {
			t.Errorf("Redis doesn't know %s", name)
		}
		if slices.Contains(flags, "write") || slices.Contains(flags, "admin") {
			t.Errorf("%s has flags %v", name, flags)
		}
	}
}

func TestReaderRefusesOtherCommands(t *testing.T) {
	r := testReader(testRedis(t))
	defer r.c.Close()
	ctx := context.Background()
	for _, args := range [][]any{{"set", "a", "1"}, {"del", "a"}, {"flushall"}, {"config", "set", "save", ""}, {"object", "freq", "a"}} {
		if err := r.do(ctx, args...).Err(); err == nil || !strings.Contains(err.Error(), "only sends read commands") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := r.pipe(ctx, []any{"type", "a"}, []any{"set", "a", "1"}); err == nil {
		t.Error("a pipeline with SET ran")
	}
	if n, _ := r.c.Exists(ctx, "a").Result(); n != 0 {
		t.Error("key a exists")
	}
}

func TestReadValue(t *testing.T) {
	r := testReader(testRedis(t))
	defer r.c.Close()
	ctx := context.Background()
	w := r.c // the test writes through the same client, bypassing reader
	w.Set(ctx, "str", "hello", 0)
	w.Set(ctx, "ttl", "x", time.Hour)
	w.Set(ctx, "big", strings.Repeat("x", maxBytes+10), 0)
	w.RPush(ctx, "list", "a", "b", "c")
	w.HSet(ctx, "hash", "f1", "v1", "f2", "v2")
	w.SAdd(ctx, "set", "m1", "m2")
	w.ZAdd(ctx, "zset", redis.Z{Score: 2, Member: "two"}, redis.Z{Score: 1, Member: "one"})
	w.XAdd(ctx, &redis.XAddArgs{Stream: "stream", ID: "1-1", Values: []any{"k", "v"}})
	for i := range 500 {
		w.HSet(ctx, "bighash", fmt.Sprint("f", i), i)
	}

	read := func(k string) value {
		t.Helper()
		v, err := r.readValue(ctx, k)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		return v
	}
	if v := read("str"); v.typ != "string" || v.str != "hello" || v.length != 5 || v.pttl != -1 || v.memory <= 0 {
		t.Errorf("str: %+v", v)
	}
	if v := read("ttl"); v.pttl <= 0 || v.pttl > 3600_000 {
		t.Errorf("ttl: pttl %d", v.pttl)
	}
	if v := read("big"); len(v.str) != maxBytes || v.length != maxBytes+10 {
		t.Errorf("big: read %d of %d bytes", len(v.str), v.length)
	}
	if v := read("list"); v.length != 3 || !slices.Equal(v.items, []item{{"0", "a"}, {"1", "b"}, {"2", "c"}}) {
		t.Errorf("list: %+v", v)
	}
	if v := read("hash"); v.length != 2 || len(v.items) != 2 {
		t.Errorf("hash: %+v", v)
	}
	if v := read("set"); v.length != 2 || len(v.items) != 2 {
		t.Errorf("set: %+v", v)
	}
	if v := read("zset"); !slices.Equal(v.items, []item{{"1", "one"}, {"2", "two"}}) {
		t.Errorf("zset: %+v", v.items)
	}
	if v := read("stream"); v.length != 1 || !slices.Equal(v.items, []item{{"1-1", "k=v"}}) {
		t.Errorf("stream: %+v", v)
	}
	v := read("bighash")
	fields := map[string]bool{}
	for _, it := range v.items {
		fields[it.k] = true
	}
	if v.length != 500 || len(v.items) != maxItems || len(fields) != maxItems {
		t.Errorf("bighash: length %d, %d items, %d distinct", v.length, len(v.items), len(fields))
	}
	if v := read("missing"); v.typ != "none" {
		t.Errorf("missing: %+v", v)
	}
}

// session drives the real model against Redis the way Bubble Tea does: commands run in
// goroutines and their messages come back in whatever order they finish.
type session struct {
	t    *testing.T
	m    model
	msgs chan tea.Msg
}

func newSession(t *testing.T, r reader) *session {
	s := &session{t: t, msgs: make(chan tea.Msg, 100_000)}
	s.m = newModel(redisBackend{r}, config{})
	s.run(s.m.Init())
	s.send(tea.WindowSizeMsg{Width: 100, Height: 30})
	return s
}

func (s *session) run(cmd tea.Cmd) {
	if cmd != nil {
		go func() { s.msgs <- cmd() }()
	}
}

func (s *session) send(msg tea.Msg) {
	s.t.Helper()
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			s.run(c)
		}
	default:
		next, cmd := s.m.Update(msg)
		s.m = next.(model)
		s.run(cmd)
		if !slices.IsSortedFunc(s.m.keys, natCompare) || len(slices.Compact(slices.Clone(s.m.keys))) != len(s.m.keys) {
			s.t.Fatalf("NoDuplicates: keys %v", s.m.keys)
		}
		if !s.m.loading && s.m.val != nil && s.m.val.key != s.m.selected {
			s.t.Fatalf("ShowsSelection: pane shows %q, selected %q", s.m.val.key, s.m.selected)
		}
	}
}

// until handles messages until ok holds.
func (s *session) until(what string, ok func(model) bool) {
	s.t.Helper()
	deadline := time.After(20 * time.Second)
	for !ok(s.m) {
		select {
		case msg := <-s.msgs:
			s.send(msg)
		case <-deadline:
			s.t.Fatalf("timed out waiting until %s: %d keys, done %v, loading %v", what, len(s.m.keys), s.m.done, s.m.loading)
		}
	}
}

var monitorLine = regexp.MustCompile(`^\+\d+\.\d+ \[\d+ ([^\]]+)\] "([^"]*)"(?: "([^"]*)")?`)

// monitor records every command Redis receives, by client address and command name.
func monitor(t *testing.T, addr string) (stop func() map[string][]string) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(conn, "MONITOR\r\n")
	rd := bufio.NewReader(conn)
	if line, _ := rd.ReadString('\n'); !strings.HasPrefix(line, "+OK") {
		t.Fatalf("MONITOR: %q", line)
	}
	seen := map[string][]string{}
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			if m := monitorLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				name := strings.ToLower(m[2])
				if (name == "object" || name == "memory" || name == "client") && m[3] != "" {
					name += "|" + strings.ToLower(m[3])
				}
				mu.Lock()
				seen[m[1]] = append(seen[m[1]], name)
				mu.Unlock()
			}
		}
	}()
	return func() map[string][]string {
		time.Sleep(100 * time.Millisecond) // let the last lines arrive
		conn.Close()
		<-done
		return seen
	}
}

// TestLiveSession runs the model against a real Redis while another client changes keys,
// presses random keys, and checks that the list and value pane settle on what Redis holds.
// MONITOR records every command; none of redis-top's may be a write.
func TestLiveSession(t *testing.T) {
	addr := testRedis(t)
	ctx := context.Background()
	w := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2, PoolSize: 1})
	defer w.Close()
	for i := range 300 {
		w.Set(ctx, fmt.Sprint("key:", i), i, 0)
	}
	writerAddr := clientAddr(t, w)

	stop := monitor(t, addr)
	r := testReader(addr)
	defer r.c.Close()
	s := newSession(t, r)
	s.m.page = 50 // pause and resume the scan many times

	// A writer changes keys for two seconds while the user moves around and rescans.
	var wg sync.WaitGroup
	quit := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		rng := rand.New(rand.NewPCG(1, 2))
		for {
			select {
			case <-quit:
				return
			default:
			}
			k := fmt.Sprint("key:", rng.IntN(400))
			switch rng.IntN(5) {
			case 0:
				w.Del(ctx, k)
			case 1:
				w.Set(ctx, k, rng.IntN(1000), time.Duration(1+rng.IntN(50))*time.Millisecond)
			case 2:
				w.Del(ctx, k)
				w.RPush(ctx, k, "a", "b") // changes the key's type
			default:
				w.Set(ctx, k, rng.IntN(1000), 0)
			}
		}
	}()
	presses := []tea.Msg{key("down"), key("down"), key("up"), key("pgdown"), key("end"), key("home"),
		key("right"), key("right"), key("left"), key("esc"), key("r")}
	rng := rand.New(rand.NewPCG(3, 4))
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		select {
		case msg := <-s.msgs:
			s.send(msg)
		case <-time.After(time.Duration(rng.IntN(20)) * time.Millisecond):
			s.send(presses[rng.IntN(len(presses))])
		}
	}
	close(quit)
	wg.Wait()
	time.Sleep(60 * time.Millisecond) // let the last short TTLs expire

	s.send(key("esc"))
	s.send(key("r"))
	for !s.m.done {
		s.until("the scan pauses or ends", func(m model) bool { return !m.scanning })
		if s.m.scanErr != nil {
			t.Fatal(s.m.scanErr)
		}
		s.send(key("esc"))
		s.send(key("end"))
	}
	for s.m.rows[s.m.cur].group { // open groups until the cursor is on a key
		s.send(key("right"))
		s.send(key("down"))
	}
	s.until("the value arrives", func(m model) bool { return !m.loading })

	want, err := w.Keys(ctx, "*").Result()
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(want, natCompare)
	if !slices.Equal(s.m.keys, want) {
		t.Errorf("list has %d keys, Redis %d", len(s.m.keys), len(want))
	}
	if s.m.val == nil || s.m.val.key != s.m.selected {
		t.Fatalf("pane shows %+v for %q", s.m.val, s.m.selected)
	}
	now, err := r.readValue(ctx, s.m.selected)
	if err != nil {
		t.Fatal(err)
	}
	if now.typ != s.m.val.typ || now.str != s.m.val.str || !slices.Equal(now.items, s.m.val.items) {
		t.Errorf("pane shows %+v, Redis has %+v", s.m.val, now)
	}

	seen := stop()
	delete(seen, writerAddr)
	sent := map[string]bool{}
	for _, names := range seen {
		for _, n := range names {
			sent[n] = true
		}
	}
	if len(sent) == 0 {
		t.Fatal("MONITOR saw no commands from redis-top")
	}
	for name := range sent {
		if flags := commandFlags(t, w, name); flags == nil || slices.Contains(flags, "write") {
			t.Errorf("redis-top sent %s, flags %v", name, flags)
		}
	}
	t.Logf("redis-top sent: %v", slices.Sorted(func(yield func(string) bool) {
		for n := range sent {
			if !yield(n) {
				return
			}
		}
	}))
}

// clientAddr is a connection's address as Redis sees it, which MONITOR prints.
func clientAddr(t *testing.T, c *redis.Client) string {
	info, err := c.Do(context.Background(), "client", "info").Text()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range strings.Fields(info) {
		if a, ok := strings.CutPrefix(f, "addr="); ok {
			return a
		}
	}
	t.Fatal("no addr in CLIENT INFO")
	return ""
}
