package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A profile is one Redis to watch: ~/.config/redis-top/<name>.conf with key = value lines.
//
//	addr          = 127.0.0.1:6379
//	socket        = /run/redis/redis-server.sock   # instead of addr, for Redis under systemd
//	container     = shop-redis-1                   # instead of addr, for Redis in Docker
//	db            = 0
//	user          = viewer                         # ACL user; omit for the default user
//	password_file = ~/.config/redis-top/shop.pass  # file whose first line is the password
//	name          = shop                           # header label
//	match         = session:*                      # starting MATCH pattern
//	delim         = :                              # separator that groups keys in the tree
//
// Flags override the profile.
var profileKeys = []string{"addr", "socket", "container", "db", "user", "password_file", "name", "match", "delim"}

func configDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "redis-top")
}

func profilePath(name string) string {
	return filepath.Join(configDir(), name+".conf")
}

// loadProfile reads a profile. A missing "default" profile is fine; any other missing one is an error.
func loadProfile(name string) (map[string]string, error) {
	values := map[string]string{}
	path := profilePath(name)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) && name == "default" {
			return values, nil
		}
		return nil, err
	}
	defer f.Close()

	known := map[string]bool{}
	for _, k := range profileKeys {
		known[k] = true
	}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || !known[k] {
			return nil, fmt.Errorf("%s:%d: expected one of %s = value", path, n, strings.Join(profileKeys, ", "))
		}
		values[k] = v
	}
	return values, sc.Err()
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// readPassword returns the first line of a password file.
func readPassword(path string) (string, error) {
	data, err := os.ReadFile(expandHome(path))
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimRight(line, "\r"), nil
}
