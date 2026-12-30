---------------------------- MODULE SharedPools ----------------------------
(* How the provider hands out and removes the nodes of shared VKE node pools.
   README.md says how to check this and how it maps to the code.

   Provider steps follow the Go code: each names its function, and a step ends
   wherever the code calls Vultr or Kubernetes, or takes or releases a lock.
   Karpenter and VKE are not modelled as they are known to behave: they may do
   anything the actions under "Environment" allow, at any time.  What those
   actions leave out is an assumption:

   A1  A listing shows VKE's state at the moment it is answered.
   A2  VKE removes a node by itself only when a pool is resized downwards.
   A3  Ids are never used again.
   A4  With FixUnclear: whatever was under way when an answer was lost or a
       controller stopped has landed by the time the provider stops waiting.

   Left out: pending and stuck nodes, the 4-minute and 30-minute limits, the
   autoscaler, the quota, recycling, pools that keep their size, pools of
   earlier versions, the premium, an answer that names another pool, and the
   names of pools.  VKE refuses a second pool of the same name; without names,
   the model allows more pools than there can be.                           *)
EXTENDS Naturals, FiniteSets

CONSTANTS
  NClaims, NPools, NNodes, NKinds,  \* bounds
  NCallers,     \* calls of Create at the same time for one NodeClaim
  MaxFaults,    \* answers from VKE that are lost, errors and refusals
  MaxCrashes,   \* how often one controller takes over from another
  Late,         \* TRUE: VKE may carry out a request after its error
  LateWrites,   \* TRUE: what a stopped controller was writing to a NodeClaim
                \* may land after the next one has started
  FixLook,      \* TRUE: look() goes by the launches from before it read the
                \* cluster, as the code does.  FALSE shows the fault this fixed.
  FixUnclear    \* TRUE: a pool is left alone while a request about it may still
                \* take effect, as in the code: see "unsettled".  FALSE shows
                \* the faults this fixed.

Claims  == 1..NClaims
Pools   == 1..NPools
Nodes   == 1..NNodes
Kinds   == 1..NKinds
GC      == 0                    \* the garbage collection controller
Callers == 1..(NClaims * NCallers)
Of(x)   == ((x - 1) % NClaims) + 1  \* the NodeClaim a call is for
Procs   == Callers \cup {GC}
None    == 99

VARIABLES
  \* The truth outside of the provider
  claim,     \* NodeClaims: [st, id]; id is status.providerID, None if empty
  registered,\* nodes whose Node object has Karpenter's registered label
  pool,      \* VKE's node pools: [st, kind, size, nodes]
  nextNode,  \* the next node id
  late,      \* requests that may still take effect
  coreHas,   \* what Create returned to core and core has yet to record
  oldWrites, \* what a stopped controller was recording: <<NodeClaim, node>>
  \* The provider's memory
  launch,    \* p.launches: [on, act, node, key, unsure, err, gen]
  tried,     \* poolMemory.tried, of all pools
  expect,    \* poolMemory.expect, 0 for nothing
  refused,   \* pools with a poolMemory.refusedAt that has not lapsed
  unsettled, \* Provider.unclear and startedAt: 1 a resize had no clear answer, so the
             \* pool is not grown; 2 its deletion had none, so its nodes are not
             \* handed out either; 3 the controller has just started and did not
             \* create the pool, so they are not collected either
  lock,      \* p.locks
  \* The calls under way
  pc, view, req, resp,
  \* Bookkeeping
  faults, crashes, shrunk, twice

outside == <<claim, registered, pool, nextNode, late, coreHas, oldWrites, faults, crashes, shrunk, twice>>
memory  == <<launch, tried, expect, refused, unsettled>>
calls   == <<pc, view, req, resp>>
vars    == <<outside, memory, lock, calls>>

Max(a, b) == IF a > b THEN a ELSE b
NoPool   == [st |-> "none", kind |-> None, size |-> 0, nodes |-> {}]
\* gen tells a launch from a later one of the same NodeClaim: a call keeps
\* the *launch it entered with, also when that has been forgotten since.
NoLaunch == [on |-> FALSE, act |-> 0, node |-> None, key |-> None, unsure |-> FALSE, err |-> "none", gen |-> 0]
Forgotten(l) == [NoLaunch EXCEPT !.gen = l.gen + 1]
NoReq    == [op |-> "none", p |-> None, n |-> None, size |-> 0, kind |-> None]
NoResp   == [r |-> "none", p |-> None, pool |-> NoPool]
NoSeen   == [pools |-> [p \in Pools |-> NoPool], reg |-> {},
             claims |-> [c \in Claims |-> [st |-> "none", id |-> None]],
             copy |-> [c \in Claims |-> NoLaunch], tried |-> {},
             unsettled |-> [p \in Pools |-> 0], holder |-> [n \in Nodes |-> None]]
NoView   == [seen |-> NoSeen, what |-> "none", n |-> None, p |-> None,
             key |-> None, plan |-> None, gen |-> 0, waiting |-> {},
             \* Read before the request and used after its answer: the sizes
             \* of the pools concerned, and whether another may grow soon
             size |-> [p \in Pools |-> 0], soon |-> FALSE]

Init ==
  /\ claim = [c \in Claims |-> [st |-> "none", id |-> None]]
  /\ registered = {} /\ nextNode = 1 /\ late = {} /\ oldWrites = {}
  /\ pool = [p \in Pools |-> NoPool]
  /\ coreHas = [c \in Claims |-> None]
  /\ launch = [c \in Claims |-> NoLaunch]
  /\ tried = {} /\ refused = {} /\ expect = [p \in Pools |-> 0] /\ unsettled = [p \in Pools |-> 0]
  /\ lock = [k \in Kinds |-> None]
  /\ pc = [x \in Procs |-> "idle"] /\ view = [x \in Procs |-> NoView]
  /\ req = [x \in Procs |-> NoReq] /\ resp = [x \in Procs |-> NoResp]
  /\ faults = 0 /\ crashes = 0 /\ shrunk = FALSE /\ twice = FALSE

Goto(x, l) == pc' = [pc EXCEPT ![x] = l]
\* The end of a call: everything local to it goes.
End(x) == /\ Goto(x, "idle") /\ view' = [view EXCEPT ![x] = NoView]
          /\ req' = [req EXCEPT ![x] = NoReq] /\ resp' = [resp EXCEPT ![x] = NoResp]
Unlock(x) == lock' = [k \in Kinds |-> IF lock[k] = x THEN None ELSE lock[k]]
\* Whether the launch a call entered with is still the one in p.launches
Mine(x) == launch[Of(x)].on /\ launch[Of(x)].gen = view[x].gen

----------------------------------------------------------------------------
(* What a look has seen *)
Up(v) == {p \in Pools : v.pools[p].st = "up"}
PoolOf(v, n) == {p \in Up(v) : n \in v.pools[p].nodes}
Wanting(v, c) == v.claims[c].st = "want" /\ v.claims[c].id = None
SameKind(v, k) == {p \in Up(v) : v.pools[p].kind = k}
\* poolMemory.size
Size(v, p) == IF expect[p] > 0 THEN expect[p] ELSE v.pools[p].size
\* With FixUnclear, what was known before the pools were listed counts too:
\* another look may since have seen the node or pool gone and forgotten it.
\* For the same reason a look forgets only what was known before its listing.
Unsettled(v, p) == Max(unsettled[p], v.unsettled[p])
\* room().free
Free(v, p) == IF Unsettled(v, p) >= 2 THEN {}
              ELSE {n \in v.pools[p].nodes : v.holder[n] = None /\ n \notin v.reg /\ n \notin tried \cup v.tried}
Coming(v, p) == Max(0, Size(v, p) - Cardinality(v.pools[p].nodes))
\* room().canGrow and room().wait
CanGrow(v, p) == p \notin refused /\ v.pools[p].size <= Size(v, p) /\ Unsettled(v, p) = 0
Waits(v, p)   == (p \notin refused /\ v.pools[p].size > Size(v, p)) \/ Unsettled(v, p) > 0
RECURSIVE Sum(_, _)
Sum(f, T) == IF T = {} THEN 0 ELSE LET e == CHOOSE e \in T : TRUE IN f[e] + Sum(f, T \ {e})

----------------------------------------------------------------------------
(* The start of each call *)

\* CloudProvider.Create -> Provider.Create: enter().  k is the kind that
\* choose() picks this time; nothing is assumed about it.
CreateStart(x, k) ==
  LET c == Of(x)
      l == launch[c]
      other == l.on /\ l.unsure /\ l.node = None /\ l.key # k
  IN /\ pc[x] = "idle" /\ claim[c].st = "want" /\ claim[c].id = None /\ coreHas[c] = None
     /\ launch' = [launch EXCEPT ![c] = IF l.on THEN [l EXCEPT !.act = @ + 1]
                                        ELSE [l EXCEPT !.on = TRUE, !.act = 1, !.key = k]]
     /\ view' = [view EXCEPT ![x] = [NoView EXCEPT !.what = IF other THEN "reconsider" ELSE "create",
                                       !.key = IF l.on THEN l.key ELSE k, !.plan = k, !.gen = l.gen]]
     /\ Goto(x, "lock")
     /\ UNCHANGED <<outside, tried, expect, refused, unsettled, lock, req, resp>>

\* CloudProvider.Delete -> Provider.Delete; core calls it only with an id
DeleteStart(x) ==
  /\ x \in Claims /\ pc[x] = "idle" /\ claim[x].st = "deleting" /\ claim[x].id # None
  /\ view' = [view EXCEPT ![x].what = "delete", ![x].n = claim[x].id]
  /\ Goto(x, "list1")
  /\ UNCHANGED <<outside, memory, lock, req, resp>>

\* garbagecollection Reconcile -> Provider.Machines
GCStart ==
  /\ pc[GC] = "idle" /\ \E p \in Pools : pool[p].st = "up"
  /\ view' = [view EXCEPT ![GC].what = "collect"]
  /\ Goto(GC, "list1")
  /\ UNCHANGED <<outside, memory, lock, req, resp>>

----------------------------------------------------------------------------
(* Locks, and look() in vke.go.  "1" steps are a look without the lock, "2"
   one with it. *)

\* lockLaunch(): the lock of the kind the launch has when the lock is got
LockLaunch(x) ==
  LET c == Of(x)
      k == IF Mine(x) THEN launch[c].key ELSE view[x].key
      l == launch[c]
      settled == ~(Mine(x) /\ l.unsure /\ l.node = None /\ l.key # view[x].plan)
  IN /\ pc[x] = "lock" /\ view[x].what \in {"create", "reconsider"} /\ lock[k] = None
     /\ \/ \* reconsider(): settled by another call meanwhile
           /\ view[x].what = "reconsider" /\ settled
           /\ view' = [view EXCEPT ![x].what = "create"]
           /\ UNCHANGED <<launch, lock, pc>>
        \/ \* serve(): another launch acted for this one, and failed
           /\ view[x].what = "create" /\ Mine(x) /\ l.err # "none"
           /\ launch' = [launch EXCEPT ![c] = IF l.err = "refused" THEN Forgotten(l)
                                              ELSE [l EXCEPT !.err = "none", !.unsure = TRUE]]
           /\ Goto(x, "return") /\ UNCHANGED <<view, lock>>
        \/ /\ IF view[x].what = "create" THEN ~(Mine(x) /\ l.err # "none") ELSE ~settled
           /\ view' = [view EXCEPT ![x].key = k]
           /\ lock' = [lock EXCEPT ![k] = x] /\ Goto(x, "list2") /\ UNCHANGED launch
     /\ UNCHANGED <<outside, tried, expect, refused, unsettled, req, resp>>

\* p.lock(lockKey(pool)), in release() and Collect()
LockPool(x) ==
  LET k == view[x].key
  IN /\ pc[x] = "lock" /\ view[x].what \in {"delete", "collect"} /\ lock[k] = None
     /\ lock' = [lock EXCEPT ![k] = x] /\ Goto(x, "list2")
     /\ UNCHANGED <<outside, memory, view, req, resp>>

\* look: p.api.ListNodePools
ListPools(x) ==
  /\ pc[x] \in {"list1", "list2"}
  /\ view' = [view EXCEPT ![x].seen = [NoSeen EXCEPT !.pools = pool,
                !.tried = IF FixUnclear THEN tried ELSE {},
                !.unsettled = IF FixUnclear THEN unsettled ELSE @]]
  /\ Goto(x, IF pc[x] = "list1" THEN "nodes1" ELSE "nodes2")
  /\ UNCHANGED <<outside, memory, lock, req, resp>>

\* look: launchesNow(), and p.cluster.Snapshot, the listing of Nodes
ListNodes(x) ==
  /\ pc[x] \in {"nodes1", "nodes2"}
  /\ view' = [view EXCEPT ![x].seen.reg = registered, ![x].seen.copy = IF FixLook THEN launch ELSE @]
  /\ Goto(x, IF pc[x] = "nodes1" THEN "claims1" ELSE "claims2")
  /\ UNCHANGED <<outside, memory, lock, req, resp>>

\* look: p.cluster.Snapshot, the listing of NodeClaims
ListClaims(x) ==
  /\ pc[x] \in {"claims1", "claims2"}
  /\ view' = [view EXCEPT ![x].seen.claims = claim]
  /\ Goto(x, IF pc[x] = "claims1" THEN "merge1" ELSE "merge2")
  /\ UNCHANGED <<outside, memory, lock, req, resp>>

\* look: the part under p.mu, with remember() and settle()
Merge(x) ==
  /\ pc[x] \in {"merge1", "merge2"}
  /\ LET v == view[x].seen
         gone(c) == v.claims[c].st \in {"none", "gone"}
         over(c) == \/ v.claims[c].id # None \/ gone(c)
                    \/ v.claims[c].st = "deleting" /\ launch[c].node = None
         drop(c) == /\ launch[c].on /\ over(c) /\ launch[c].act = 0
                    /\ FixLook => /\ v.copy[c].on /\ v.copy[c].gen = launch[c].gen
                                  /\ v.copy[c].node = launch[c].node
         holders(n) == {c \in Claims : v.claims[c].id = n}
              \cup {c \in Claims : launch[c].on /\ launch[c].node = n /\ ~drop(c) /\ v.claims[c].id = None}
              \cup {c \in Claims : v.copy[c].on /\ v.copy[c].node = n /\ ~gone(c) /\ v.claims[c].id = None}
     IN \* No call is under way for a launch that is dropped, so gen can stay.
        /\ launch' = [c \in Claims |-> IF drop(c) THEN [NoLaunch EXCEPT !.gen = launch[c].gen] ELSE launch[c]]
        /\ view' = [view EXCEPT ![x].seen =
              IF pc[x] = "merge1" /\ view[x].what = "delete" THEN [NoSeen EXCEPT !.pools = v.pools]
              ELSE [v EXCEPT !.copy = NoSeen.copy, !.holder =
                [n \in Nodes |-> IF holders(n) = {} THEN None ELSE CHOOSE c \in holders(n) : TRUE]]]
        /\ tried' = {n \in tried : PoolOf(v, n) # {} \/ (FixUnclear /\ n \notin v.tried)}
        /\ expect' = [p \in Pools |-> IF p \notin Up(v) \/ v.pools[p].size = expect[p] THEN 0 ELSE expect[p]]
        /\ refused' = refused \cap Up(v)
  /\ Goto(x, IF pc[x] = "merge1" THEN "decide1" ELSE "decide2")
  /\ UNCHANGED <<outside, unsettled, lock, req, resp>>

\* settle(): what is expected of a pool's size lapses after settleTime
ExpectLapses(p) ==
  /\ expect[p] # 0 /\ expect' = [expect EXCEPT ![p] = 0]
  /\ UNCHANGED <<outside, launch, tried, refused, unsettled, lock, calls>>
\* room(): a pool that VKE refused to grow may be asked again after refusedGrowth
RefusalLapses(p) ==
  /\ p \in refused /\ refused' = refused \ {p}
  /\ UNCHANGED <<outside, launch, tried, expect, unsettled, lock, calls>>
\* LeaveAlone is over (A4)
Settles(p) ==
  /\ unsettled[p] # 0 /\ oldWrites = {} /\ \A r \in late : r.p # p
  /\ \A x \in Procs : ~(pc[x] = "wait" /\ req[x].p = p)
  /\ unsettled' = [unsettled EXCEPT ![p] = 0]
  /\ UNCHANGED <<outside, launch, tried, expect, refused, lock, calls>>

----------------------------------------------------------------------------
(* launch.go *)

\* assign(): the free nodes of the kind to its launches that have none, lowest
\* number first.  Gives <<launch', holder'>>.
RECURSIVE Hand(_, _, _, _)
Hand(l, h, ws, ns) ==
  IF ws = {} \/ ns = {} THEN <<l, h>>
  ELSE LET w == CHOOSE w \in ws : \A o \in ws : w <= o
           n == CHOOSE n \in ns : \A o \in ns : n <= o
       IN Hand([l EXCEPT ![w].node = n, ![w].err = "none"], [h EXCEPT ![n] = w], ws \ {w}, ns \ {n})
Waiting(l, v, k) == {c \in Claims : l[c].on /\ l[c].key = k /\ l[c].node = None /\ Wanting(v, c)}
Assigned(ls, v, k) ==
  LET listed == UNION {v.pools[p].nodes : p \in SameKind(v, k)}
      \* VKE may have replaced the node since it was given out.
      l == [c \in Claims |-> IF ls[c].on /\ ls[c].key = k /\ ls[c].node \notin listed
                             THEN [ls[c] EXCEPT !.node = None] ELSE ls[c]]
  IN Hand(l, v.holder, Waiting(l, v, k), UNION {Free(v, p) : p \in SameKind(v, k)})

\* reconsider(), after its look: a node of the first kind, or the new kind
Reconsider(x) ==
  /\ pc[x] = "decide2" /\ view[x].what = "reconsider"
  /\ LET c == Of(x)
         a == Assigned(launch, view[x].seen, view[x].key)[1]
     IN launch' = IF ~Mine(x) THEN a
                  ELSE [a EXCEPT ![c].unsure = FALSE, ![c].key = IF a[c].node = None THEN view[x].plan ELSE @]
  /\ view' = [view EXCEPT ![x].seen = NoSeen, ![x].what = "create"]
  /\ Unlock(x) /\ Goto(x, "lock")
  /\ UNCHANGED <<outside, tried, expect, refused, unsettled, req, resp>>

\* serve(): assign(), then what provide() decides
Serve(x) ==
  /\ pc[x] = "decide2" /\ view[x].what = "create"
  /\ LET v == view[x].seen
         k == view[x].key
         a == Assigned(launch, v, k)
         w == [v EXCEPT !.holder = a[2]]
         ws == Waiting(a[1], v, k)
         coming == Sum([p \in Pools |-> IF p \in SameKind(v, k) THEN Coming(w, p) ELSE 0], Pools)
         lacking == Cardinality(ws) - coming
         grow == {p \in SameKind(v, k) : CanGrow(w, p)}
         largest == CHOOSE p \in grow : \A o \in grow : Size(w, p) >= Size(w, o)
     IN /\ launch' = a[1]
        /\ IF Cardinality(ws) <= coming \/ (grow = {} /\ \E p \in SameKind(v, k) : Waits(w, p))
           THEN Goto(x, "return") /\ UNCHANGED req /\ view' = [view EXCEPT ![x].seen = NoSeen]
           ELSE /\ Goto(x, "wait")
                /\ view' = [view EXCEPT ![x].seen = w, ![x].waiting = ws,
                     ![x].size = [p \in Pools |-> IF p \in grow THEN Size(w, p) ELSE 0],
                     ![x].soon = grow # {} /\ \E p \in SameKind(v, k) : Waits(w, p)]
                /\ req' = [req EXCEPT ![x] =
                     IF grow # {}
                     THEN [op |-> "resize", p |-> largest, n |-> None, size |-> Size(w, largest) + lacking, kind |-> k]
                     ELSE [op |-> "create", p |-> None, n |-> None, size |-> lacking, kind |-> k]]
  /\ UNCHANGED <<outside, tried, expect, refused, unsettled, lock, resp>>

\* provide(): VKE refuses to grow a pool, and not for want of the plan.  The
\* next one is tried, by what was read before the first; after the last, a pool
\* is created, unless one may be grown soon.
Refused(x) ==
  /\ pc[x] = "wait" /\ view[x].what = "create" /\ resp[x].r = "refused" /\ req[x].op = "resize"
  /\ refused' = refused \cup {req[x].p}
  /\ LET size == [view[x].size EXCEPT ![req[x].p] = 0]
         lacking == req[x].size - view[x].size[req[x].p]
         grow == {p \in Pools : size[p] > 0}
         largest == CHOOSE p \in grow : \A o \in grow : size[p] >= size[o]
         ws == view[x].waiting
         calm == [d \in Claims |-> IF d \in ws THEN [launch[d] EXCEPT !.unsure = FALSE] ELSE launch[d]]
     IN IF grow = {} /\ view[x].soon
        THEN /\ launch' = Assigned(calm, view[x].seen, view[x].key)[1]
             /\ Goto(x, "return") /\ req' = [req EXCEPT ![x] = NoReq]
             /\ view' = [view EXCEPT ![x].seen = NoSeen, ![x].waiting = {}, ![x].size = NoView.size, ![x].soon = FALSE]
        ELSE /\ view' = [view EXCEPT ![x].size = size]
             /\ req' = [req EXCEPT ![x] =
                  IF grow # {} THEN [op |-> "resize", p |-> largest, n |-> None, size |-> size[largest] + lacking, kind |-> view[x].key]
                  ELSE [op |-> "create", p |-> None, n |-> None, size |-> lacking, kind |-> view[x].key]]
             /\ UNCHANGED <<launch, pc>>
  /\ resp' = [resp EXCEPT ![x] = NoResp]
  /\ UNCHANGED <<outside, tried, expect, unsettled, lock>>

\* serve() after VKE's answer to provide()/createPool().  A refusal here is one
\* that ends the attempt: the plan is not available, or creating was refused.
Served(x) ==
  /\ pc[x] = "wait" /\ view[x].what = "create" /\ resp[x].r # "none"
  /\ LET c == Of(x)
         r == resp[x].r
         ws == view[x].waiting
         resized == req[x].op = "resize"
         calm == [d \in Claims |-> IF d \in ws THEN [launch[d] EXCEPT !.unsure = FALSE] ELSE launch[d]]
         told == [d \in Claims |-> IF d \in ws \ {c} /\ launch[d].node = None /\ launch[d].act > 0
                                   THEN [launch[d] EXCEPT !.err = r] ELSE launch[d]]
         v == IF r = "ok" THEN [view[x].seen EXCEPT !.pools[resp[x].p] = resp[x].pool] ELSE view[x].seen
     IN /\ launch' = IF r \in {"ok", "notfound"} THEN Assigned(calm, v, view[x].key)[1]
                     ELSE IF ~Mine(x) THEN told
                     ELSE [told EXCEPT ![c] = IF r = "refused" THEN Forgotten(@) ELSE [@ EXCEPT !.unsure = TRUE]]
        /\ expect' = IF r = "ok" /\ resized THEN [expect EXCEPT ![req[x].p] = req[x].size] ELSE expect
        /\ unsettled' = IF FixUnclear /\ r = "error" /\ resized
                        THEN [unsettled EXCEPT ![req[x].p] = Max(@, 1)] ELSE unsettled
  /\ Goto(x, "return")
  /\ view' = [view EXCEPT ![x].seen = NoSeen, ![x].waiting = {}, ![x].size = NoView.size, ![x].soon = FALSE]
  /\ req' = [req EXCEPT ![x] = NoReq] /\ resp' = [resp EXCEPT ![x] = NoResp]
  /\ UNCHANGED <<outside, tried, refused, lock>>

\* The end of Create: result(), unlock, leave().  Without a node it returns
\* ErrPending or an error, and core calls it again.
CreateReturn(x) ==
  LET c == Of(x)
      n == IF Mine(x) THEN launch[c].node ELSE None
      had == IF claim[c].id # None THEN claim[c].id ELSE coreHas[c]
  IN /\ pc[x] = "return"
     /\ coreHas' = IF n # None /\ claim[c].id = None THEN [coreHas EXCEPT ![c] = n] ELSE coreHas
     /\ twice' = (twice \/ ((LateWrites => crashes = 0) /\ n # None /\ had \notin {None, n} /\ \E p \in Pools : had \in pool[p].nodes))
     /\ launch' = IF Mine(x) THEN [launch EXCEPT ![c].act = @ - 1] ELSE launch
     /\ Unlock(x) /\ End(x)
     /\ UNCHANGED <<claim, registered, pool, nextNode, late, oldWrites, faults, crashes, shrunk, tried, expect, refused, unsettled>>

----------------------------------------------------------------------------
(* remove.go *)

\* Delete() after its first look: not listed is not found
DeleteLooked(x) ==
  /\ pc[x] = "decide1" /\ view[x].what = "delete"
  /\ LET v == view[x].seen
         ps == PoolOf(v, view[x].n)
     IN IF ps = {}
        THEN /\ Goto(x, "notfound") /\ view' = [view EXCEPT ![x] = NoView]
             /\ launch' = IF launch[x].on THEN [launch EXCEPT ![x] = Forgotten(@)] ELSE launch
        ELSE /\ Goto(x, "lock") /\ UNCHANGED launch
             /\ view' = [view EXCEPT ![x].seen = NoSeen, ![x].key = v.pools[CHOOSE p \in ps : TRUE].kind]
  /\ UNCHANGED <<outside, tried, expect, refused, unsettled, lock, req, resp>>

\* Machines() and Reconcile: choose something that no NodeClaim has and that is
\* not to be kept.  Collect()'s own first look adds nothing and is left out.
\* The grace period of 2 minutes stands for unsettled = 3.
GCLooked ==
  /\ pc[GC] = "decide1"
  /\ LET v == view[GC].seen
         wanted(k) == \E c \in Claims : launch[c].on /\ launch[c].key = k /\ launch[c].node = None /\ Wanting(v, c)
         pick(p, n) == /\ view' = [view EXCEPT ![GC].seen = NoSeen, ![GC].n = n, ![GC].p = p, ![GC].key = v.pools[p].kind]
                       /\ Goto(GC, "lock") /\ UNCHANGED <<req, resp>>
     IN \/ \E p \in Up(v) :
             /\ Unsettled(v, p) < 3
             /\ \/ \E n \in v.pools[p].nodes :
                     v.holder[n] = None /\ (wanted(v.pools[p].kind) => n \in v.reg) /\ pick(p, n)
                \/ v.pools[p].nodes = {} /\ ~wanted(v.pools[p].kind) /\ pick(p, None)
        \/ End(GC)
  /\ UNCHANGED <<outside, memory, lock>>

\* release() and removeNode() up to the request; and Collect() of a pool
\* without a node
Remove(x) ==
  /\ pc[x] = "decide2" /\ view[x].what \in {"delete", "collect"}
  /\ LET v == view[x].seen
         n == view[x].n
         p == IF n = None THEN view[x].p ELSE CHOOSE q \in Pools : q \in PoolOf(v, n)
         nodes == v.pools[p].nodes
         others == nodes \ {n}
         last == Size(v, p) <= 1 /\ others = {}
         unclear == others # {} /\ others \subseteq tried
         heldByOther == \/ \E c \in Claims : c # x /\ v.claims[c].id = n
                        \/ v.holder[n] \notin {None, x}
         ask(op) == /\ req' = [req EXCEPT ![x] = [op |-> op, p |-> p, n |-> n, size |-> 0, kind |-> None]]
                    /\ Goto(x, "wait") /\ UNCHANGED <<resp, lock>>
                    /\ view' = [view EXCEPT ![x].seen = [NoSeen EXCEPT !.tried = tried \cap {n}],
                                            ![x].size[p] = Size(v, p)]
         stop == Unlock(x) /\ End(x) /\ UNCHANGED tried
     IN IF n = None
        THEN IF v.pools[p].st = "up" /\ nodes = {} THEN ask("delpool") /\ UNCHANGED tried ELSE stop
        ELSE IF PoolOf(v, n) = {} \/ heldByOther
        THEN IF x = GC THEN stop
             ELSE Goto(x, "notfound") /\ Unlock(x) /\ view' = [view EXCEPT ![x] = NoView] /\ UNCHANGED <<tried, req, resp>>
        ELSE IF last THEN ask("delpool") /\ UNCHANGED tried
        ELSE IF unclear THEN stop
        ELSE ask("delnode") /\ tried' = tried \cup {n}
  /\ UNCHANGED <<outside, launch, expect, refused, unsettled>>

\* removeNode()/deletePool() after VKE's answer
Removed(x) ==
  /\ pc[x] = "wait" /\ view[x].what \in {"delete", "collect"} /\ resp[x].r # "none"
  /\ LET p == req[x].p
     IN /\ expect' = IF resp[x].r = "ok" /\ req[x].op = "delnode"
                     THEN [expect EXCEPT ![p] = Max(1, view[x].size[p] - 1)] ELSE expect
        /\ unsettled' = IF FixUnclear /\ resp[x].r = "error" /\ req[x].op = "delpool"
                        THEN [unsettled EXCEPT ![p] = Max(@, 2)] ELSE unsettled
        \* Refused, so the node is not going; but after an earlier attempt
        \* whose answer was lost, it still may be.
        /\ tried' = IF resp[x].r = "refused" THEN tried \ ({req[x].n} \ view[x].seen.tried) ELSE tried
  /\ Unlock(x) /\ End(x)
  /\ UNCHANGED <<outside, launch, refused>>

----------------------------------------------------------------------------
(* Environment: Karpenter core and users *)
CoreCreates(c) ==
  /\ claim[c].st = "none" /\ claim' = [claim EXCEPT ![c].st = "want"]
  /\ UNCHANGED <<registered, pool, nextNode, late, coreHas, oldWrites, faults, crashes, shrunk, twice, memory, lock, calls>>
\* Any NodeClaim may be deleted at any time.
CoreDeletes(c) ==
  /\ claim[c].st = "want" /\ claim' = [claim EXCEPT ![c].st = "deleting"]
  /\ UNCHANGED <<registered, pool, nextNode, late, coreHas, oldWrites, faults, crashes, shrunk, twice, memory, lock, calls>>
\* The status patch after Create
CoreRecords(c) ==
  /\ coreHas[c] # None /\ claim[c].st \in {"want", "deleting"}
  /\ claim' = [claim EXCEPT ![c].id = coreHas[c]] /\ coreHas' = [coreHas EXCEPT ![c] = None]
  /\ UNCHANGED <<registered, pool, nextNode, late, oldWrites, faults, crashes, shrunk, twice, memory, lock, calls>>
\* The same patch by a controller that has stopped since.  It is a merge patch
\* without a resource version, so it also replaces what is there.
OldWriteLands(w) ==
  /\ oldWrites' = oldWrites \ {w}
  /\ claim' = IF claim[w[1]].st \in {"want", "deleting"} THEN [claim EXCEPT ![w[1]].id = w[2]] ELSE claim
  /\ UNCHANGED <<registered, pool, nextNode, late, coreHas, faults, crashes, shrunk, twice, memory, lock, calls>>
\* The finalizer goes: after Delete said not found, or when there is no id
CoreFinalizes(c) ==
  /\ \/ pc[c] = "notfound"
     \/ pc[c] = "idle" /\ claim[c].st = "deleting" /\ claim[c].id = None /\ coreHas[c] = None
  /\ claim' = [claim EXCEPT ![c] = [st |-> "gone", id |-> None]]
  /\ End(c)
  /\ UNCHANGED <<registered, pool, nextNode, late, coreHas, oldWrites, faults, crashes, shrunk, twice, memory, lock>>
CoreRegisters(c) ==
  /\ claim[c].st = "want" /\ claim[c].id # None /\ claim[c].id \notin registered
  /\ \E p \in Pools : claim[c].id \in pool[p].nodes
  /\ registered' = registered \cup {claim[c].id}
  /\ UNCHANGED <<claim, pool, nextNode, late, coreHas, oldWrites, faults, crashes, shrunk, twice, memory, lock, calls>>

(* Environment: VKE *)
NewNodes(k) == nextNode..(nextNode + k - 1)
\* What a request does, as a relation on pool, nextNode and shrunk, and which
\* pool the answer is about; None is a 404.
Effect(r, who) ==
  \/ /\ r.op = "create"
     /\ \E p \in Pools :
          /\ pool[p].st = "none" /\ \A q \in Pools : q < p => pool[q].st # "none"
          /\ nextNode + r.size - 1 <= NNodes
          /\ pool' = [pool EXCEPT ![p] = [st |-> "up", kind |-> r.kind, size |-> r.size, nodes |-> NewNodes(r.size)]]
          /\ nextNode' = nextNode + r.size /\ who = p /\ UNCHANGED shrunk
  \/ /\ r.op = "resize" /\ pool[r.p].st = "up" /\ r.size >= pool[r.p].size
     /\ LET k == r.size - pool[r.p].size
        IN /\ nextNode + k - 1 <= NNodes
           /\ pool' = [pool EXCEPT ![r.p].size = r.size, ![r.p].nodes = @ \cup NewNodes(k)]
           /\ nextNode' = nextNode + k /\ who = r.p /\ UNCHANGED shrunk
  \/ /\ r.op = "resize" /\ pool[r.p].st = "up" /\ r.size < pool[r.p].size
     /\ \E keep \in SUBSET pool[r.p].nodes :  \* A2: VKE chooses
          /\ Cardinality(keep) = r.size \/ (Cardinality(pool[r.p].nodes) < r.size /\ keep = pool[r.p].nodes)
          /\ pool' = [pool EXCEPT ![r.p].size = r.size, ![r.p].nodes = keep]
     /\ shrunk' = TRUE /\ who = r.p /\ UNCHANGED nextNode
  \/ /\ r.op = "delnode" /\ r.n \in pool[r.p].nodes
     /\ pool' = [pool EXCEPT ![r.p].size = Max(1, @ - 1), ![r.p].nodes = @ \ {r.n}]
     /\ who = r.p /\ UNCHANGED <<nextNode, shrunk>>
  \/ /\ r.op = "delpool" /\ pool[r.p].st = "up"
     /\ pool' = [pool EXCEPT ![r.p] = [NoPool EXCEPT !.st = "gone"]]
     /\ who = r.p /\ UNCHANGED <<nextNode, shrunk>>
  \/ /\ \/ r.op \in {"resize", "delpool"} /\ pool[r.p].st # "up"
        \/ r.op = "delnode" /\ r.n \notin pool[r.p].nodes
     /\ who = None /\ UNCHANGED <<pool, nextNode, shrunk>>

Open(x) == pc[x] = "wait" /\ resp[x].r = "none"
VkeDoes(x) ==
  /\ Open(x)
  /\ \E who \in Pools \cup {None} :
       /\ Effect(req[x], who)
       /\ \/ /\ resp' = [resp EXCEPT ![x] = IF who = None THEN [NoResp EXCEPT !.r = "notfound"]
                                          ELSE [r |-> "ok", p |-> who, pool |-> pool'[who]]]
             /\ UNCHANGED faults
          \/ /\ faults < MaxFaults /\ faults' = faults + 1  \* the answer is lost
             /\ resp' = [resp EXCEPT ![x].r = "error"]
  /\ UNCHANGED <<claim, registered, late, coreHas, oldWrites, crashes, twice, memory, lock, pc, view, req>>
VkeFails(x) ==
  /\ Open(x) /\ faults < MaxFaults /\ faults' = faults + 1
  /\ \/ resp' = [resp EXCEPT ![x].r = "refused"] /\ UNCHANGED late
     \/ resp' = [resp EXCEPT ![x].r = "error"] /\ UNCHANGED late
     \/ Late /\ resp' = [resp EXCEPT ![x].r = "error"] /\ late' = late \cup {req[x]}
  /\ UNCHANGED <<claim, registered, pool, nextNode, coreHas, oldWrites, crashes, shrunk, twice, memory, lock, pc, view, req>>
VkeDoesLate(r) ==
  /\ \E who \in Pools \cup {None} :
       /\ Effect(r, who)
       \* FixUnclear: for a while after its start, the provider leaves alone
       \* every pool that it has not created itself.
       /\ unsettled' = IF FixUnclear /\ r.op = "create" /\ crashes > 0
                       THEN [unsettled EXCEPT ![who] = 3] ELSE unsettled
  /\ late' = late \ {r}
  /\ UNCHANGED <<claim, registered, coreHas, oldWrites, faults, crashes, twice, launch, tried, expect, refused, lock, calls>>
\* or never, after all
VkeNeverDoes(r) ==
  /\ late' = late \ {r}
  /\ UNCHANGED <<claim, registered, pool, nextNode, coreHas, oldWrites, faults, crashes, shrunk, twice, memory, lock, calls>>

\* The controller stops anywhere and another starts, with nothing remembered.
Takeover ==
  /\ crashes < MaxCrashes /\ crashes' = crashes + 1
  /\ late' = IF Late THEN late \cup {req[x] : x \in {y \in Procs : Open(y)}} ELSE late
  /\ oldWrites' = IF LateWrites THEN oldWrites \cup {<<c, coreHas[c]>> : c \in {d \in Claims : coreHas[d] # None}} ELSE {}
  /\ coreHas' = [c \in Claims |-> None]
  /\ launch' = [c \in Claims |-> NoLaunch]
  /\ tried' = {} /\ refused' = {} /\ expect' = [p \in Pools |-> 0] /\ lock' = [k \in Kinds |-> None]
  /\ unsettled' = [p \in Pools |-> IF FixUnclear /\ pool[p].st = "up" THEN 3 ELSE 0]
  /\ pc' = [x \in Procs |-> "idle"] /\ view' = [x \in Procs |-> NoView]
  /\ req' = [x \in Procs |-> NoReq] /\ resp' = [x \in Procs |-> NoResp]
  /\ UNCHANGED <<claim, registered, pool, nextNode, faults, shrunk, twice>>

----------------------------------------------------------------------------
Provider ==
  \/ \E x \in Callers : \/ \E k \in Kinds : CreateStart(x, k)
                        \/ DeleteStart(x) \/ LockLaunch(x) \/ Reconsider(x) \/ Serve(x)
                        \/ Refused(x) \/ Served(x) \/ CreateReturn(x) \/ DeleteLooked(x)
  \/ GCStart \/ GCLooked
  \/ \E x \in Procs : LockPool(x) \/ ListPools(x) \/ ListNodes(x) \/ ListClaims(x)
                      \/ Merge(x) \/ Remove(x) \/ Removed(x)
  \/ \E p \in Pools : ExpectLapses(p) \/ RefusalLapses(p) \/ Settles(p)
Environment ==
  \/ \E c \in Claims : CoreCreates(c) \/ CoreDeletes(c) \/ CoreRecords(c)
                       \/ CoreFinalizes(c) \/ CoreRegisters(c)
  \/ \E w \in oldWrites : OldWriteLands(w)
  \/ \E x \in Procs : VkeDoes(x) \/ VkeFails(x)
  \/ \E r \in late : VkeDoesLate(r) \/ VkeNeverDoes(r)
  \/ Takeover
Next == Provider \/ Environment
Spec == Init /\ [][Next]_vars

----------------------------------------------------------------------------
(* What must hold *)
\* What a NodeClaim was given: recorded, or about to be.
Given(c) == IF claim[c].id # None THEN claim[c].id ELSE coreHas[c]
Live == UNION {pool[p].nodes : p \in Pools}

\* No node is given to two NodeClaims.
OneNodeOneClaim ==
  \A c, d \in Claims : c # d /\ Given(c) # None => Given(c) # Given(d)
\* No NodeClaim is given a second node while it has a first.  With LateWrites
\* this is not asked after a takeover: the record of the first may land late,
\* and the second then replaces it.  That leaves a spare node to collect.
OneClaimOneNode == ~twice
\* The node of a NodeClaim that is not being deleted stays.
UsedNodesStay ==
  \A c \in Claims : claim[c].st = "want" /\ Given(c) # None => Given(c) \in Live
\* No resize lowers a pool's size.
NeverShrinks == ~shrunk
\* No lock outlives the call that took it.
LockHasOwner == \A k \in Kinds : lock[k] # None => pc[lock[k]] \notin {"idle", "notfound"}
=============================================================================
