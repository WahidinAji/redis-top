package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// readCommands lists every command redis-top sends. reader refuses the rest, so no key
// press can change data. Subcommands use Redis's own "command|subcommand" names, which
// the tests look up in COMMAND INFO to check that none of them writes.
var readCommands = map[string]bool{
	"scan": true, "type": true, "pttl": true, "object|encoding": true, "memory|usage": true,
	"strlen": true, "getrange": true,
	"hlen": true, "hscan": true,
	"llen": true, "lrange": true,
	"scard": true, "sscan": true,
	"zcard": true, "zrange": true,
	"xlen": true, "xrevrange": true,
	"info": true, "dbsize": true,
}

const (
	scanCount = 1000      // COUNT hint for each SCAN step
	maxItems  = 200       // elements read from a hash, list, set, sorted set or stream
	maxBytes  = 64 * 1024 // bytes read from a string
)

func commandName(args []any) string {
	name := strings.ToLower(fmt.Sprint(args[0]))
	if (name == "object" || name == "memory") && len(args) > 1 {
		name += "|" + strings.ToLower(fmt.Sprint(args[1]))
	}
	return name
}

type reader struct{ c *redis.Client }

func (r reader) check(args []any) error {
	if name := commandName(args); !readCommands[name] {
		return fmt.Errorf("redis-top only sends read commands, not %s", name)
	}
	return nil
}

func (r reader) do(ctx context.Context, args ...any) *redis.Cmd {
	if err := r.check(args); err != nil {
		cmd := redis.NewCmd(ctx, args...)
		cmd.SetErr(err)
		return cmd
	}
	return r.c.Do(ctx, args...)
}

// pipe sends several commands in one round trip and returns their replies in order.
func (r reader) pipe(ctx context.Context, cmds ...[]any) ([]*redis.Cmd, error) {
	for _, args := range cmds {
		if err := r.check(args); err != nil {
			return nil, err
		}
	}
	p := r.c.Pipeline()
	out := make([]*redis.Cmd, len(cmds))
	for i, args := range cmds {
		out[i] = p.Do(ctx, args...)
	}
	_, err := p.Exec(ctx)
	if errors.Is(err, redis.Nil) {
		err = nil
	}
	return out, err
}

// scanPage runs one SCAN step and returns the next cursor, "0" when the scan is done.
func (r reader) scanPage(ctx context.Context, cursor, pattern string) (string, []string, error) {
	args := []any{"scan", cursor, "count", scanCount}
	if pattern != "" && pattern != "*" {
		args = append(args, "match", pattern)
	}
	res, err := r.do(ctx, args...).Slice()
	if err != nil {
		return "", nil, err
	}
	if len(res) != 2 {
		return "", nil, fmt.Errorf("unexpected SCAN reply %v", res)
	}
	keys, err := stringList(res[1])
	return fmt.Sprint(res[0]), keys, err
}

type item struct{ k, v string }

// A value is one key as read at one moment. typ is "none" when the key no longer exists.
type value struct {
	key      string
	typ      string
	encoding string
	pttl     int64 // milliseconds; -1 means no expiry
	memory   int64 // bytes; -1 when MEMORY USAGE isn't available
	length   int64 // elements, or bytes for a string
	str      string
	items    []item
	at       time.Time
}

// errChanged means the key changed type between TYPE and the read that followed.
var errChanged = errors.New("key changed type while reading")

// readValue reads a key, retrying when another program replaces it with another type mid-read.
func (r reader) readValue(ctx context.Context, key string) (value, error) {
	for range 3 {
		v, err := r.readOnce(ctx, key)
		if !errors.Is(err, errChanged) {
			return v, err
		}
	}
	return value{}, errChanged
}

func (r reader) readOnce(ctx context.Context, key string) (value, error) {
	v := value{key: key, memory: -1, at: time.Now()}
	head, err := r.pipe(ctx,
		[]any{"type", key}, []any{"pttl", key},
		[]any{"object", "encoding", key}, []any{"memory", "usage", key})
	if err != nil && head[0].Err() != nil {
		return v, head[0].Err()
	}
	v.typ, _ = head[0].Text()
	v.pttl, _ = head[1].Int64()
	v.encoding, _ = head[2].Text()
	if n, err := head[3].Int64(); err == nil {
		v.memory = n
	}
	if v.typ == "none" {
		return v, nil
	}

	var body []*redis.Cmd
	switch v.typ {
	case "string":
		body, err = r.pipe(ctx, []any{"strlen", key}, []any{"getrange", key, 0, maxBytes - 1})
		if err == nil {
			v.length, _ = body[0].Int64()
			v.str, err = body[1].Text()
		}
	case "list":
		body, err = r.pipe(ctx, []any{"llen", key}, []any{"lrange", key, 0, maxItems - 1})
		if err == nil {
			v.length, _ = body[0].Int64()
			var vals []string
			vals, err = stringList(body[1].Val())
			for i, s := range vals {
				v.items = append(v.items, item{strconv.Itoa(i), s})
			}
		}
	case "zset":
		body, err = r.pipe(ctx, []any{"zcard", key}, []any{"zrange", key, 0, maxItems - 1, "withscores"})
		if err == nil {
			v.length, _ = body[0].Int64()
			var vals []string
			vals, err = stringList(body[1].Val())
			for i := 0; i+1 < len(vals); i += 2 {
				v.items = append(v.items, item{vals[i+1], vals[i]})
			}
		}
	case "hash", "set":
		lenCmd, scanCmd := "hlen", "hscan"
		if v.typ == "set" {
			lenCmd, scanCmd = "scard", "sscan"
		}
		v.length, err = r.do(ctx, lenCmd, key).Int64()
		if err == nil {
			v.items, err = r.scanMembers(ctx, scanCmd, key, v.typ == "hash")
		}
	case "stream":
		body, err = r.pipe(ctx, []any{"xlen", key}, []any{"xrevrange", key, "+", "-", "count", maxItems})
		if err == nil {
			v.length, _ = body[0].Int64()
			v.items, err = streamEntries(body[1].Val())
		}
	}
	if err != nil && strings.HasPrefix(err.Error(), "WRONGTYPE") {
		return v, errChanged
	}
	return v, err
}

// scanMembers reads up to maxItems hash fields or set members with HSCAN or SSCAN.
// A scan can return a member twice, so it skips members it already has.
func (r reader) scanMembers(ctx context.Context, cmd, key string, pairs bool) ([]item, error) {
	var items []item
	seen := map[string]bool{}
	cursor := "0"
	for range 50 {
		res, err := r.do(ctx, cmd, key, cursor, "count", maxItems).Slice()
		if err != nil {
			return items, err
		}
		if len(res) != 2 {
			return items, fmt.Errorf("unexpected %s reply %v", strings.ToUpper(cmd), res)
		}
		vals, err := stringList(res[1])
		if err != nil {
			return items, err
		}
		step := 1
		if pairs {
			step = 2
		}
		for i := 0; i+step-1 < len(vals) && len(items) < maxItems; i += step {
			if seen[vals[i]] {
				continue
			}
			seen[vals[i]] = true
			it := item{k: vals[i]}
			if pairs {
				it.v = vals[i+1]
			}
			items = append(items, it)
		}
		cursor = fmt.Sprint(res[0])
		if cursor == "0" || len(items) >= maxItems {
			break
		}
	}
	return items, nil
}

// streamEntries turns XREVRANGE's [[id, [field, value, ...]], ...] into id and "field=value" pairs.
func streamEntries(res any) ([]item, error) {
	entries, ok := res.([]any)
	if !ok {
		return nil, fmt.Errorf("unexpected XREVRANGE reply %v", res)
	}
	var items []item
	for _, e := range entries {
		pair, ok := e.([]any)
		if !ok || len(pair) != 2 {
			return nil, fmt.Errorf("unexpected stream entry %v", e)
		}
		fields, err := stringList(pair[1])
		if err != nil {
			return nil, err
		}
		var parts []string
		for i := 0; i+1 < len(fields); i += 2 {
			parts = append(parts, fields[i]+"="+fields[i+1])
		}
		items = append(items, item{fmt.Sprint(pair[0]), strings.Join(parts, " ")})
	}
	return items, nil
}

func stringList(res any) ([]string, error) {
	list, ok := res.([]any)
	if !ok {
		return nil, fmt.Errorf("unexpected reply %v", res)
	}
	out := make([]string, len(list))
	for i, x := range list {
		out[i] = fmt.Sprint(x)
	}
	return out, nil
}

// A meta is what the key list shows next to a key.
type meta struct {
	typ          string // "none" once the key is gone
	pttl, memory int64
	at           time.Time
}

// readMeta reads the type, TTL and memory use of a few keys in one round trip.
func (r reader) readMeta(ctx context.Context, keys []string) map[string]meta {
	var cmds [][]any
	for _, k := range keys {
		cmds = append(cmds, []any{"type", k}, []any{"pttl", k}, []any{"memory", "usage", k})
	}
	res, _ := r.pipe(ctx, cmds...)
	out := map[string]meta{}
	if res == nil {
		return out
	}
	now := time.Now()
	for i, k := range keys {
		typ, err := res[3*i].Text()
		if err != nil {
			continue
		}
		v := meta{typ: typ, memory: -1, at: now}
		v.pttl, _ = res[3*i+1].Int64()
		if n, err := res[3*i+2].Int64(); err == nil {
			v.memory = n
		}
		out[k] = v
	}
	return out
}

// An info is one INFO reading, for the header and the stats panels.
type info struct {
	at                      time.Time
	version, role           string
	memory, peak, maxmemory int64
	frag                    float64
	clients, blocked, ops   int64
	keys, expired, evicted  int64
	hits, misses, commands  int64
	inKbps, outKbps         float64
	uptime                  time.Duration
}

func (r reader) readInfo(ctx context.Context) (info, error) {
	cmds, err := r.pipe(ctx, []any{"info"}, []any{"dbsize"})
	if err != nil {
		return info{}, err
	}
	text, _ := cmds[0].Text()
	in := info{at: time.Now()}
	in.keys, _ = cmds[1].Int64()
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseInt(v, 10, 64)
		f, _ := strconv.ParseFloat(v, 64)
		switch k {
		case "redis_version":
			in.version = v
		case "role":
			in.role = v
		case "used_memory":
			in.memory = n
		case "used_memory_peak":
			in.peak = n
		case "maxmemory":
			in.maxmemory = n
		case "mem_fragmentation_ratio":
			in.frag = f
		case "connected_clients":
			in.clients = n
		case "blocked_clients":
			in.blocked = n
		case "instantaneous_ops_per_sec":
			in.ops = n
		case "instantaneous_input_kbps":
			in.inKbps = f
		case "instantaneous_output_kbps":
			in.outKbps = f
		case "total_commands_processed":
			in.commands = n
		case "keyspace_hits":
			in.hits = n
		case "keyspace_misses":
			in.misses = n
		case "expired_keys":
			in.expired = n
		case "evicted_keys":
			in.evicted = n
		case "uptime_in_seconds":
			in.uptime = time.Duration(n) * time.Second
		}
	}
	return in, nil
}

// containerAddr finds a Docker container's IP, so Redis is reachable without a published port.
// name may end in :port; the port defaults to 6379.
func containerAddr(name string) (string, error) {
	port := "6379"
	if i := strings.LastIndex(name, ":"); i > 0 {
		name, port = name[:i], name[i+1:]
	}
	out, err := exec.Command("docker", "inspect", "-f",
		"{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", name).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker inspect %s: %s", name, strings.TrimSpace(string(out)))
	}
	ips := strings.Fields(string(out))
	if len(ips) == 0 {
		return "", fmt.Errorf("container %s has no IP address; is it running with host networking?", name)
	}
	return ips[0] + ":" + port, nil
}
