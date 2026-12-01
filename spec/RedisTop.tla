------------------------------ MODULE RedisTop ------------------------------
(* The key list and value pane of redis-top, talking to a Redis that other
   programs change at the same time.

   The client walks the keyspace with SCAN and fetches the selected key's value.
   Replies can arrive in any order, because the Go client spreads requests over
   a connection pool. Other programs create, change, delete and expire keys
   between any two steps.

   Each switch below turns one safeguard off, so TLC can show the bug it stops:
     CheckSeq  drop value replies that don't answer the latest request
     CheckGen  drop scan replies from a scan the user has restarted
     Dedupe    skip keys already in the list, because SCAN can return a key twice *)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    Keys,       \* key names
    NSlots,     \* hash table slots, which SCAN visits in cursor order
    Slot,       \* Slot[k] is the slot that holds key k
    MaxEnv,     \* how many changes other programs make
    MaxUser,    \* how many selections and rescans the user makes
    CheckSeq, CheckGen, Dedupe

ASSUME Slot \in [Keys -> 1..NSlots] /\ NSlots \in Nat \ {0}

Done == NSlots + 1      \* the cursor after the last slot
None == "none"

VARIABLES
    db,         \* db[k] is the version of k's value, or 0 if k doesn't exist
    clock,      \* goes up on every change, so a key's versions only grow
    env,        \* changes other programs have left
    user,       \* actions the user has left
    msgs,       \* requests and replies in flight
    gen,        \* the current scan; a rescan starts a new one
    cursor,     \* the next slot to request, or Done
    list,       \* keys in the list, in arrival order
    selected,   \* the selected key, or None
    seq,        \* number of the latest value request
    selClock,   \* clock when the user selected the key
    loading,    \* the value pane waits for a reply
    shown,      \* the value pane: [key, ver, readAt]; key is None when empty
    stable,     \* ghost: keys that existed for the whole current scan
    seen        \* ghost: keys that existed at some point in the current scan

vars == <<db, clock, env, user, msgs, gen, cursor, list, selected, seq,
          selClock, loading, shown, stable, seen>>

Range(s) == {s[i] : i \in DOMAIN s}
Empty == [key |-> None, ver |-> 0, readAt |-> 0]
Present == {k \in Keys : db[k] > 0}

RECURSIVE SeqOf(_)
SeqOf(S) == IF S = {} THEN <<>>
            ELSE LET x == CHOOSE x \in S : TRUE IN <<x>> \o SeqOf(S \ {x})

ScanReq(g, s) == [type |-> "scan", gen |-> g, slot |-> s]
GetReq(n, k) == [type |-> "get", seq |-> n, key |-> k]

-----------------------------------------------------------------------------
Init ==
    /\ db \in [Keys -> {0, 1}]
    /\ clock = 1
    /\ env = MaxEnv
    /\ user = MaxUser
    /\ msgs = {ScanReq(1, 1)}
    /\ gen = 1
    /\ cursor = 1
    /\ list = <<>>
    /\ selected = None
    /\ seq = 0
    /\ selClock = 0
    /\ loading = FALSE
    /\ shown = Empty
    /\ stable = Present
    /\ seen = Present

(* Other programs *)

Write(k) ==     \* create or change k
    /\ env > 0
    /\ db' = [db EXCEPT ![k] = clock + 1]
    /\ clock' = clock + 1
    /\ env' = env - 1
    /\ seen' = seen \cup {k}
    /\ UNCHANGED <<user, msgs, gen, cursor, list, selected, seq, selClock,
                   loading, shown, stable>>

Remove(k) ==    \* delete k, or let it expire
    /\ env > 0
    /\ db[k] > 0
    /\ db' = [db EXCEPT ![k] = 0]
    /\ clock' = clock + 1
    /\ env' = env - 1
    /\ stable' = stable \ {k}
    /\ UNCHANGED <<user, msgs, gen, cursor, list, selected, seq, selClock,
                   loading, shown, seen>>

(* The user *)

Select(k) ==
    /\ user > 0
    /\ k \in Range(list)
    /\ user' = user - 1
    /\ selected' = k
    /\ seq' = seq + 1
    /\ selClock' = clock
    /\ loading' = TRUE
    /\ msgs' = msgs \cup {GetReq(seq + 1, k)}
    /\ UNCHANGED <<db, clock, env, gen, cursor, list, shown, stable, seen>>

Rescan ==       \* refresh, or a new MATCH pattern
    /\ user > 0
    /\ user' = user - 1
    /\ gen' = gen + 1
    /\ cursor' = 1
    /\ list' = <<>>
    /\ msgs' = msgs \cup {ScanReq(gen + 1, 1)}
    /\ stable' = Present
    /\ seen' = Present
    /\ UNCHANGED <<db, clock, env, selected, seq, selClock, loading, shown>>

(* Redis. A SCAN step returns every key in its slot, and may repeat keys from
   slots it already visited. That is the guarantee Redis documents: a full
   scan returns every key that exists for the whole scan, maybe more than once. *)

ServeScan(m) ==
    /\ m.type = "scan"
    /\ \E dup \in SUBSET {k \in Present : Slot[k] < m.slot} :
           msgs' = (msgs \ {m}) \cup
                   {[type |-> "scanR", gen |-> m.gen, slot |-> m.slot,
                     keys |-> {k \in Present : Slot[k] = m.slot} \cup dup]}
    /\ UNCHANGED <<db, clock, env, user, gen, cursor, list, selected, seq,
                   selClock, loading, shown, stable, seen>>

ServeGet(m) ==
    /\ m.type = "get"
    /\ msgs' = (msgs \ {m}) \cup
               {[type |-> "getR", seq |-> m.seq, key |-> m.key,
                 ver |-> db[m.key], readAt |-> clock]}
    /\ UNCHANGED <<db, clock, env, user, gen, cursor, list, selected, seq,
                   selClock, loading, shown, stable, seen>>

(* The client *)

AddKeys(keys) ==
    IF Dedupe THEN list \o SeqOf(keys \ Range(list)) ELSE list \o SeqOf(keys)

RecvScan(r) ==
    /\ r.type = "scanR"
    /\ IF CheckGen /\ r.gen # gen
         THEN /\ msgs' = msgs \ {r}
              /\ UNCHANGED <<cursor, list>>
         ELSE /\ list' = AddKeys(r.keys)
              /\ cursor' = r.slot + 1
              /\ msgs' = (msgs \ {r}) \cup
                         (IF r.slot < NSlots THEN {ScanReq(gen, r.slot + 1)} ELSE {})
    /\ UNCHANGED <<db, clock, env, user, gen, selected, seq, selClock, loading,
                   shown, stable, seen>>

RecvGet(r) ==
    /\ r.type = "getR"
    /\ msgs' = msgs \ {r}
    \* Without CheckSeq the client takes any reply for the selected key.
    /\ IF IF CheckSeq THEN r.seq = seq ELSE r.key = selected
         THEN /\ shown' = [key |-> r.key, ver |-> r.ver, readAt |-> r.readAt]
              /\ loading' = FALSE
         ELSE UNCHANGED <<shown, loading>>
    /\ UNCHANGED <<db, clock, env, user, gen, cursor, list, selected, seq,
                   selClock, stable, seen>>

Deliver == \E m \in msgs : ServeScan(m) \/ ServeGet(m) \/ RecvScan(m) \/ RecvGet(m)

Next ==
    \/ \E k \in Keys : Write(k) \/ Remove(k) \/ Select(k)
    \/ Rescan
    \/ Deliver

Spec == Init /\ [][Next]_vars /\ WF_vars(Deliver)

-----------------------------------------------------------------------------
(* Safety *)

TypeOK ==
    /\ db \in [Keys -> Nat]
    /\ cursor \in 1..Done
    /\ Range(list) \subseteq Keys
    /\ selected \in Keys \cup {None}
    /\ loading \in BOOLEAN
    /\ stable \subseteq seen

\* The list never shows a key twice.
NoDuplicates == \A i, j \in DOMAIN list : i # j => list[i] # list[j]

\* A finished scan lists every key that existed for the whole scan.
ScanComplete == cursor = Done => stable \subseteq Range(list)

\* The list only shows keys that existed at some point during the current scan.
ScanSound == Range(list) \subseteq seen

\* Once loaded, the value pane shows the selected key ...
ShowsSelection == ~loading /\ shown.key # None => shown.key = selected

\* ... read from Redis after the user selected it.
FreshValue == ~loading /\ shown.key # None => shown.readAt >= selClock

(* Liveness *)

ScanFinishes == <>[](cursor = Done)
ValueArrives == loading ~> ~loading
=============================================================================
