---------------------------------- MODULE MC ----------------------------------
(* Model values for TLC: two keys in two slots, so a scan can return key "a"
   from slot 1 again while it reads slot 2. *)
EXTENDS RedisTop

MCKeys == {"a", "b"}
MCSlot == [k \in MCKeys |-> IF k = "a" THEN 1 ELSE 2]
=============================================================================
