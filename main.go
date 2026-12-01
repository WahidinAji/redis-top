// redis-top: a read-only terminal viewer for Redis keys and values.
//
// It walks the keyspace with SCAN, never KEYS, so it doesn't block Redis. It only sends the
// read commands listed in redis.go. spec/RedisTop.tla models how the key list and value pane
// stay correct while other programs change Redis.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/redis/go-redis/v9"
)

type config struct {
	addr, socket, container string
	db                      int
	user, passwordFile      string
	name, pattern, delim    string
	label                   string // where Redis is, for the header
}

// quiet drops go-redis's log lines, which would draw over the TUI. Errors reach the screen
// through the requests that failed.
type quiet struct{}

func (quiet) Printf(context.Context, string, ...any) {}

func fail(code int, format string, args ...any) {
	fmt.Fprintf(os.Stderr, "redis-top: "+format+"\n", args...)
	os.Exit(code)
}

func main() {
	var cfg config
	var themeName, profile string
	flag.StringVar(&profile, "profile", "default", "profile to load from "+profilePath("<profile>"))
	flag.StringVar(&cfg.addr, "addr", "127.0.0.1:6379", "Redis host:port")
	flag.StringVar(&cfg.socket, "socket", "", "Redis Unix socket, e.g. /run/redis/redis-server.sock")
	flag.StringVar(&cfg.container, "container", "", "Docker container running Redis, optionally name:port")
	flag.IntVar(&cfg.db, "db", 0, "database number")
	flag.StringVar(&cfg.user, "user", "", "ACL user (default: Redis's default user)")
	flag.StringVar(&cfg.passwordFile, "password_file", "", "file whose first line is the password; $REDISCLI_AUTH also works")
	flag.StringVar(&cfg.name, "name", "", "label shown in the header")
	flag.StringVar(&cfg.pattern, "match", "", "starting MATCH pattern, e.g. 'session:*'")
	flag.StringVar(&cfg.delim, "delim", ":", "separator that groups keys in the tree")
	flag.StringVar(&themeName, "theme", "", "dark, light or terminal (default: the last one picked with t, else dark)")
	flag.Parse()

	values, err := loadProfile(profile)
	if err != nil {
		fail(2, "%v", err)
	}
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for _, k := range profileKeys {
		if v, ok := values[k]; ok && !set[k] {
			if err := flag.Set(k, v); err != nil {
				fail(2, "%s: %s: %v", profilePath(profile), k, err)
			}
		}
	}

	opt := &redis.Options{
		DB:              cfg.db,
		Username:        cfg.user,
		Password:        os.Getenv("REDISCLI_AUTH"),
		Protocol:        2,
		DisableIdentity: true,
		PoolSize:        4,
	}
	if cfg.passwordFile != "" {
		if opt.Password, err = readPassword(cfg.passwordFile); err != nil {
			fail(1, "%v", err)
		}
	}
	switch {
	case cfg.socket != "":
		opt.Network, opt.Addr, cfg.label = "unix", cfg.socket, cfg.socket
	case cfg.container != "":
		if opt.Addr, err = containerAddr(cfg.container); err != nil {
			fail(1, "%v", err)
		}
		cfg.label = cfg.container + " (" + opt.Addr + ")"
	default:
		if _, _, err := net.SplitHostPort(cfg.addr); err != nil {
			cfg.addr = net.JoinHostPort(strings.Trim(cfg.addr, "[]"), "6379")
		}
		opt.Addr, cfg.label = cfg.addr, cfg.addr
	}
	if cfg.db != 0 {
		cfg.label += fmt.Sprintf(" db%d", cfg.db)
	}

	redis.SetLogger(quiet{})
	client := redis.NewClient(opt)
	defer client.Close()
	r := reader{client}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	_, err = r.readInfo(ctx)
	cancel()
	if err != nil {
		fail(1, "can't reach Redis at %s: %v", cfg.label, err)
	}

	m := newModel(redisBackend{r}, cfg)
	m.theme = savedTheme()
	if themeName != "" {
		if m.theme = themeIndex(themeName); m.theme < 0 {
			fail(2, "-theme must be dark, light or terminal")
		}
	}
	applyTheme(themes[m.theme])
	if _, err := tea.NewProgram(m, tea.WithAltScreen()).Run(); err != nil {
		fail(1, "%v", err)
	}
}
