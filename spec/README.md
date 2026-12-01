# redis-top model

`RedisTop.tla` models the key list and value pane of redis-top while other programs change
Redis. TLC, the TLA+ model checker, explores every order of events within the bounds below.

## What the model includes

- The client walks the keyspace with `SCAN`, one request at a time, and fetches the selected key's value.
- Replies arrive in any order, because the Go client sends requests over a connection pool.
- Between any two steps, other programs create, change, delete or expire keys.
- The user selects keys, and rescans to refresh or to change the `MATCH` pattern. A rescan can
  start while replies from the old scan are still in flight.
- A `SCAN` step returns every key in its hash slot and can repeat keys from slots it already
  visited. Redis documents this guarantee: a full scan returns every key that exists for the
  whole scan, maybe more than once.

## Properties

| Property | Meaning |
|---|---|
| `NoDuplicates` | The list never shows a key twice. |
| `ScanComplete` | A finished scan lists every key that existed for the whole scan. |
| `ScanSound` | The list only shows keys that existed at some point during the current scan. |
| `ShowsSelection` | Once loaded, the value pane shows the selected key. |
| `FreshValue` | Redis read that value after the user selected the key. |
| `ScanFinishes` | Every scan finishes. |
| `ValueArrives` | The value pane never stays in the loading state. |

## Safeguards

The Go code must keep these three rules. Each config turns one rule off, and TLC finds the bug.

| Rule | Config without it | TLC's counterexample |
|---|---|---|
| Number each value request and drop replies that don't answer the latest one. Matching only on the key isn't enough. | `MC_noseq` | Select `a`, `a` changes, refresh `a`. The first reply arrives last and the pane shows the old value. `FreshValue` fails. |
| Tag scan requests with the scan they belong to and drop replies from an older scan. | `MC_nogen` | A reply from the scan before a rescan adds a key that was deleted before the rescan. `ScanSound` fails. |
| Skip keys the list already has. | `MC_nodedupe` | `SCAN` returns `a` again while it reads the next slot. `NoDuplicates` fails. |

## Run it

The script runs TLC in a Java container, so the host only needs Docker. It downloads
`tla2tools.jar` v1.7.4 from the TLA+ GitHub releases into `~/.cache/tla/` the first time.

```bash
./check.sh             # MC.cfg: every property, all safeguards on. Must pass.
./check.sh MC_safety   # safety only, with larger bounds. Must pass.
./check.sh MC_noseq    # one safeguard off. Must fail. Same for MC_nogen and MC_nodedupe.
```

| Config | Bounds | States | Time |
|---|---|---|---|
| `MC` | 2 keys, 2 changes, 3 user actions | 997,610 | about 2 min |
| `MC_safety` | 2 keys, 3 changes, 3 user actions | 4,339,546 | 35 s |

Times are from an 8-core laptop. With three keys and three changes, the model had over 70 million
states and didn't finish in 10 minutes.

## What the model leaves out

- Rendering, key presses and layout.
- How the client reads each type: `GET`, `HGETALL`, `LRANGE` and the rest. The model treats a
  value as one version number.
- Redis Cluster, where each node has its own keyspace and its own `SCAN` cursor.
- Read-only access. Go tests check that instead. Every command goes through one function with
  an allowlist, and a test compares the allowlist with Redis's `COMMAND INFO` flags.
