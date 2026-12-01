# redis-top

`redis-top` is a read-only terminal viewer for Redis. Four panels at the top graph the last
few minutes of operations per second, memory, misses per second and network traffic. Below
them, a tree folds keys on `:` into groups, with each key's type, TTL and size, and the right
pane shows the selected key's value.

It walks the keyspace with `SCAN`, never `KEYS`, so it doesn't block Redis on a large database.
It sends only the read commands listed in [`redis.go`](redis.go) and refuses everything else.

## Preview

![redis-top showing live stats, a key tree, and the fields of a Redis hash](docs/preview.png)

Download the [full HTML gallery](docs/gallery.html) and open it in a browser to see all seven terminal captures.

## Install

On Linux or macOS, download the latest release into `/usr/local/bin`:

```bash
curl -fsSL https://raw.githubusercontent.com/WahidinAji/redis-top/main/install.sh | sh
```

Run the same command again to upgrade. The release binaries are static, so the server doesn't
need Go. To install without sudo or to pin a release, set the variables on `sh`:

```bash
curl -fsSL https://raw.githubusercontent.com/WahidinAji/redis-top/main/install.sh | BIN_DIR=~/.local/bin VERSION=v0.1.0 sh
```

To build from source, you need Go 1.24 or newer:

```bash
git clone https://github.com/WahidinAji/redis-top.git
cd redis-top
go build -o redis-top .
```

## Connect

```bash
redis-top                                         # 127.0.0.1:6379
redis-top -addr 10.0.0.5                          # port 6379 unless you give one
redis-top -socket /run/redis/redis-server.sock    # Redis under systemd
redis-top -container shop-redis-1                 # Redis in Docker, no published port needed
redis-top -db 2 -match 'session:*'
```

`-container` looks up the container's IP with `docker inspect` and connects to port 6379, or
the port after a colon, such as `shop-redis-1:6380`. The host can reach a container's IP
directly, but Redis must listen on more than `127.0.0.1` inside the container. The official
`redis` image does.

For a password, set `REDISCLI_AUTH` as you would for `redis-cli`, or put the password on the
first line of a file and pass `-password_file`. Add `-user` for an ACL user. redis-top doesn't
take the password as a flag, because other users on the machine can read flags with `ps`.

Redis Cluster and TLS aren't supported yet.

## Profiles

Save each Redis's settings in `~/.config/redis-top/<name>.conf`. The default profile is
`default.conf`. To use `shop.conf`, run `redis-top -profile shop`.

```ini
container     = shop-redis-1
db            = 0
user          = viewer
password_file = ~/.config/redis-top/shop.pass
name          = shop                # header label
match         = session:*           # starting MATCH pattern
delim         = :                   # separator that groups keys in the tree
```

Use `addr` or `socket` instead of `container` for Redis outside Docker. Flags with the same
names override the profile.

## Keys

| Key | Action |
|---|---|
| `↑` `↓` `pgup` `pgdn` `home` `end` | Move through the keys. |
| `→` or `enter` | Open a group. On a key, move to the value pane to scroll it; `esc` comes back. |
| `←` | Close a group, or go to the parent group. |
| `/` | Set the `MATCH` pattern, such as `user:*`. An empty pattern matches every key. |
| `r` | Scan again and reload the selected value. |
| `t` | Cycle through dark, light and terminal themes. redis-top saves your choice. |
| `q` | Quit. |

Keys sort with numbers in order, so `user:2` comes before `user:10`. A group that holds only
one group shows as one row, such as `cache:product:`. Use `-delim` to group on another
separator. redis-top reads the type, TTL and size of the rows on screen only, and reads them
again after 10 seconds.

redis-top loads 10,000 keys, then loads more when you move near the end. Values show up to 200
elements, or the first 64 KB of a string. JSON strings are indented and coloured, and binary
strings show as a hex dump. The panels hide when the terminal is smaller than 90×24.

## Read-only

Every command goes through one function that checks it against an allowlist. A test asks Redis
for each allowed command's flags with `COMMAND INFO` and fails if any of them can write. Another
test records a session with `MONITOR` and checks every command redis-top sent, including the
`HELLO` that go-redis sends when it connects.

To enforce read-only access on the server side as well, create an ACL user for redis-top:

```
ACL SETUSER viewer on >password ~* +@read +info +ping +hello
```

## How it stays correct

Redis changes while you look at it, and replies can arrive in any order, because the client
sends requests over a connection pool. [`spec/RedisTop.tla`](spec/RedisTop.tla) models the key
list and value pane in TLA+, and the TLC model checker checks every order of events within
small bounds. [`spec/README.md`](spec/README.md) lists the properties and how to run the checks.

The model found three rules the code must keep:

- Number each value request and show only the reply to the latest one. Matching on the key
  isn't enough: select a key, it changes, press `r`, and the first reply can arrive last.
- Tag scan requests with the scan they belong to, and drop replies from a scan the user restarted.
- Skip keys the list already has, because `SCAN` can return a key twice.

`model_test.go` replays the counterexamples TLC found, and runs the model as a randomized
simulation over the real `Update` code, checking the spec's properties after every step.
`redis_test.go` runs a session against a real Redis while another client changes keys, then
checks that the list and value pane match what Redis holds.

## Tests

```bash
go test ./...          # starts a throwaway redis:7 container with Docker
go test -short ./...   # skips the tests that need Redis
```

To use an existing Redis instead of a container, set `REDIS_TEST_ADDR`. The tests run
`FLUSHALL` on it first, so never point it at a Redis whose data you need.
