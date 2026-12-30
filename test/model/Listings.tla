------------------------------ MODULE Listings ------------------------------
(* What the provider does when VKE's listing of a pool does not show what the
   pool really is: a size or a node that is reported late, a node that VKE
   replaces, one that stays pending and one that never comes.  README.md says
   how to check this and how it maps to the code.

   SharedPools.tla is about calls that overlap, with a VKE that lists at once
   what it has.  Here it is the other way round: one call of the provider runs
   at a time, and VKE and Karpenter may do anything the actions under
   "Environment" allow between its look and its request, and between calls.

   Time is not modelled.  Where the code asks whether a time has passed, either
   answer is possible, within this assumption:

   B1  With Patient: VKE has reported a change by the time that the provider
       stops waiting for it (settleTime, LeaveAlone, the grace period of garbage
       collection and missingNodeAfter), and a node that is ever going to be
       active is so before StuckNodeAfter.

   Left out: what SharedPools.tla covers (answers without a clear result, a
   takeover in the middle of a call), more than one kind of node, pools that
   keep their size, the autoscaler, the quota, and pools of earlier versions. *)
EXTENDS Naturals, FiniteSets

CONSTANTS
  NClaims, NPools, NNodes,  \* bounds
  MaxBreaks,    \* how often one of the three things below happens
  Replaced,     \* TRUE: VKE may replace an instance
  MaxRestarts,  \* how often the controller starts again between two calls
  Lag,          \* TRUE: sizes and nodes may be listed late
  Bad,          \* TRUE: a node may stay pending for ever
  Lost,         \* TRUE: a node may never be listed
  Patient       \* see B1

Claims == 1..NClaims
Pools  == 1..NPools
Nodes  == 1..NNodes
None   == 99

VARIABLES
  claim,    \* NodeClaims: [st, id]
  reg,      \* nodes registered by Karpenter
  pool,     \* VKE's pools, as listed and as they are; see NoPool
  next,     \* the next node id
  breaks, restarts,
  mem,      \* p.memory; see NoMem
  stuck,    \* nodes seen pending for StuckNodeAfter
  orphans,  \* what garbage collection has seen without a NodeClaim
  todo,     \* what it has still to collect in this pass
  call,     \* the call under way
  hurt,     \* the provider removed a node that a NodeClaim still wants
  dud,      \* a NodeClaim was given a node that was already on its way out
  shrunk    \* a resize lowered a pool's size
vke  == <<pool, next, breaks>>
prov == <<mem, stuck, orphans, todo, call, restarts>>
seen == <<hurt, dud, shrunk>>
vars == <<claim, reg, vke, prov, seen>>

Max(a, b) == IF a > b THEN a ELSE b
Card(s) == Cardinality(s)
\* size and nodes are what is listed.  real is the true size.  coming nodes are
\* being made and not listed; none will come for lost ones.  Of the listed
\* nodes, going are deleted, old are being replaced, pending are not active,
\* and of these bad never will be.
NoPool == [st |-> "none", size |-> 0, nodes |-> {}, real |-> 0, coming |-> 0, lost |-> 0,
           going |-> {}, old |-> {}, pending |-> {}, bad |-> {}]
\* poolMemory.  recent are the nodes in tried whose deletion was asked for less
\* than settleTime ago.  crowded and short: "no", "new", and "long" once
\* settleTime or missingNodeAfter has passed.  hold is what LeaveAlone does
\* after a start.
NoMem  == [expect |-> 0, tried |-> {}, recent |-> {}, deleted |-> {}, doubtful |-> {},
           crowded |-> "no", short |-> "no", hold |-> FALSE]
NoCall == [op |-> "none", p |-> None, n |-> None, c |-> None, size |-> 0, first |-> FALSE, ws |-> {}]

Init ==
  /\ claim = [c \in Claims |-> [st |-> "none", id |-> None]] /\ reg = {}
  /\ pool = [p \in Pools |-> NoPool] /\ next = 1 /\ breaks = 0 /\ restarts = 0
  /\ mem = [p \in Pools |-> NoMem] /\ stuck = {} /\ orphans = {} /\ todo = {} /\ call = NoCall
  /\ hurt = FALSE /\ dud = FALSE /\ shrunk = FALSE

Up == {p \in Pools : pool[p].st = "up"}
Listed == UNION {pool[p].nodes : p \in Up}
Wanting == {c \in Claims : claim[c].st = "want" /\ claim[c].id = None}
Held == {claim[c].id : c \in Claims} \ {None}

----------------------------------------------------------------------------
(* The provider's look: remember() and settle() in pool.go *)
CaughtUp(p) == pool[p].size = pool[p].real /\ pool[p].going = {} /\ pool[p].coming = 0

SizeOf(m, p) == IF m[p].expect > 0 THEN m[p].expect ELSE pool[p].size
Present(m, p) == pool[p].nodes \ m[p].deleted

\* settle(), when settleTime has passed for the pools in late, and
\* missingNodeAfter for those in gone.
Settle(p, late, gone) ==
  LET o == mem[p]
      old == p \in late
      e == IF o.expect = pool[p].size \/ old THEN 0 ELSE o.expect
      d == IF old THEN {} ELSE o.deleted \cap pool[p].nodes
      present == pool[p].nodes \ d
      size == IF e > 0 THEN e ELSE pool[p].size
      many == Card(present) > size
      few == Card(present) < size
  IN [expect |-> e, deleted |-> d, tried |-> o.tried \cap pool[p].nodes,
      recent |-> IF old THEN {} ELSE o.recent \cap pool[p].nodes,
      doubtful |-> (IF old THEN {} ELSE o.doubtful \cap pool[p].nodes) \cup (IF many THEN present ELSE {}),
      crowded |-> IF ~many THEN "no" ELSE IF o.crowded = "long" \/ (o.crowded = "new" /\ old) THEN "long" ELSE "new",
      short |-> IF ~few THEN "no" ELSE IF o.short = "long" \/ (o.short = "new" /\ p \in gone) THEN "long" ELSE "new",
      hold |-> o.hold /\ ~old]
\* A look: which times have passed, and what is then remembered.  Do says what
\* the call goes on to do.
Lates == {p \in Up : mem[p] # NoMem /\ (Patient => CaughtUp(p))}
\* LeaveAlone after a start ends for all pools at once.
LeftAlone == {p \in Up : mem[p].hold}
MostLates == IF LeftAlone \subseteq Lates THEN Lates ELSE Lates \ LeftAlone
\* missingNodeAfter and StuckNodeAfter are longer than LeaveAlone, and begin with
\* a look after the start.
Started(p, late) == ~mem[p].hold \/ p \in late
Gones(late) == {p \in Up : mem[p].short = "new" /\ (Patient => CaughtUp(p)) /\ Started(p, late)}
Pends(late) == UNION {IF Patient THEN pool[p].bad ELSE pool[p].pending : p \in {o \in Up : Started(o, late)}}
LookWith(Do(_, _), late, gone, new) ==
  Do([p \in Pools |-> IF p \in Up THEN Settle(p, late, gone) ELSE NoMem],
     (stuck \cap UNION {pool[p].pending : p \in Up}) \cup new)
Look(Do(_, _)) ==
  \E late \in {l \in SUBSET Lates : LeftAlone \subseteq l \/ LeftAlone \cap l = {}} : \E gone \in SUBSET Gones(late), new \in SUBSET Pends(late) : LookWith(Do, late, gone, new)

----------------------------------------------------------------------------
(* room() in pool.go, for a pool as in q *)
Room(m, s, q, p) ==
  LET present == q.nodes \ m[p].deleted
      size == IF m[p].expect > 0 THEN m[p].expect ELSE q.size
      bad == present \cap s
      open == {n \in present \ s : n \notin Held /\ n \notin reg /\ n \notin m[p].tried}
      doubt == open \cap m[p].doubtful
      missing == m[p].short = "long"
      none == bad # {} \/ missing
  IN [free |-> IF m[p].hold THEN {} ELSE open \ doubt,
      coming |-> IF missing THEN 0 ELSE Max(0, size - (Card(present) - Card(doubt))),
      grow |-> ~none /\ ~m[p].hold /\ q.size <= size,
      wait |-> ~none /\ (m[p].hold \/ q.size > size), size |-> size]

\* assign(): gives the free nodes of the pools, fs, to the NodeClaims in ws
RECURSIVE Hand(_, _, _)
Hand(cl, ws, fs) ==
  IF ws = {} \/ fs = {} THEN cl
  ELSE LET c == CHOOSE c \in ws : \A o \in ws : c <= o
           n == CHOOSE n \in fs : \A o \in fs : n <= o
       IN Hand([cl EXCEPT ![c].id = n], ws \ {c}, fs \ {n})
\* rank(): one pool after another, and in each the active nodes first
Give(cl, ws, fs, pending) ==
  LET a == Hand(cl, ws, fs \ pending)
      rest == {c \in ws : a[c].id = None}
  IN Hand(a, rest, fs \cap pending)
RECURSIVE GiveAll(_, _, _, _)
GiveAll(cl, ws, free, ps) ==
  IF ps = {} THEN cl
  ELSE LET p == CHOOSE p \in ps : \A o \in ps : p <= o
           a == Give(cl, ws, free[p], pool[p].pending)
       IN GiveAll(a, {c \in ws : a[c].id = None}, free, ps \ {p})
\* A node that VKE is replacing cannot be told from another before its
\* replacement is listed.
Outgoing == UNION {pool[p].going \cup (IF Card(pool[p].nodes) > pool[p].real THEN pool[p].old ELSE {}) : p \in Up}
GivesDud(cl, out) == \E c \in Claims : claim[c].id = None /\ cl[c].id \in out
RECURSIVE Sum(_, _)
Sum(f, T) == IF T = {} THEN 0 ELSE LET e == CHOOSE e \in T : TRUE IN f[e] + Sum(f, T \ {e})

\* Create, up to the request: serve(), assign() and provide()
Launch1(m, s) ==
  LET room == [p \in Up |-> Room(m, s, pool[p], p)]
      a == GiveAll(claim, Wanting, [p \in Up |-> room[p].free], Up)
      ws == {c \in Wanting : a[c].id = None}
      lacking == Card(ws) - Sum([p \in Up |-> room[p].coming], Up)
      grow == {p \in Up : room[p].grow}
      largest == CHOOSE p \in grow : \A o \in grow : room[p].size >= room[o].size
  IN /\ claim' = a /\ dud' = (dud \/ GivesDud(a, Outgoing)) /\ mem' = m /\ stuck' = s
     /\ call' = IF ws = {} \/ lacking <= 0 \/ (grow = {} /\ \E p \in Up : room[p].wait) THEN NoCall
                ELSE IF grow # {}
                THEN [NoCall EXCEPT !.op = "resize", !.p = largest, !.size = room[largest].size + lacking, !.ws = ws]
                ELSE [NoCall EXCEPT !.op = "create", !.size = lacking, !.ws = ws]
     /\ UNCHANGED <<reg, vke, orphans, todo, restarts, hurt, shrunk>>
LaunchNow == call = NoCall /\ Wanting # {}
Launch == LaunchNow /\ Look(Launch1)

\* k more nodes for a pool q: some are listed at once
Promised == Sum([p \in Up |-> pool[p].coming], Up)
Added(q, k) ==
  {[q EXCEPT !.nodes = @ \cup new, !.pending = @ \cup new, !.bad = @ \cup b, !.coming = @ + k - Card(new)] :
     new \in {next..(next + j - 1) : j \in IF Lag THEN 0..k ELSE {k}},
     b \in IF Bad /\ breaks < MaxBreaks THEN {{}} \cup {{n} : n \in next..(next + k - 1)} ELSE {{}}}
Fits(p, q) == q.bad \subseteq q.nodes
Broken(p, q) == breaks + Card(q.bad \ pool[p].bad)
Counted(q, z) == [q EXCEPT !.real = z, !.size = z]
\* The answer names the pool as it is now; serve() assigns once more.
Answered(p, q) ==
  LET m == [mem EXCEPT ![p].expect = IF call.op = "resize" THEN call.size ELSE 0]
      a == Give(claim, call.ws \cap Wanting, Room(m, stuck, q, p).free, q.pending)
  IN /\ pool' = [pool EXCEPT ![p] = q] /\ next' = next + Card(q.nodes \ pool[p].nodes) /\ breaks' = Broken(p, q)
     /\ mem' = m /\ claim' = a /\ dud' = (dud \/ GivesDud(a, Outgoing'))
     /\ call' = NoCall /\ UNCHANGED <<reg, stuck, orphans, todo, restarts, hurt>>
Launched ==
  \/ /\ call.op = "resize" /\ pool[call.p].st = "up" /\ call.size >= pool[call.p].real
     /\ LET q == pool[call.p]
            k == call.size - q.real
        IN /\ next + Promised + k - 1 <= NNodes
           /\ \E r \in Added(q, k) : Fits(call.p, r) /\
                \E z \in IF Lag THEN {q.size, call.size} ELSE {call.size} :
                  Answered(call.p, [r EXCEPT !.real = call.size, !.size = z])
     /\ UNCHANGED shrunk
  \/ /\ call.op = "resize" /\ pool[call.p].st = "up" /\ call.size < pool[call.p].real
     /\ shrunk' = TRUE /\ call' = NoCall
     /\ UNCHANGED <<claim, reg, vke, mem, stuck, orphans, todo, restarts, hurt, dud>>
  \/ /\ call.op = "resize" /\ pool[call.p].st # "up" /\ call' = NoCall
     /\ UNCHANGED <<claim, reg, vke, mem, stuck, orphans, todo, restarts, seen>>
  \/ /\ call.op = "create" /\ next + Promised + call.size - 1 <= NNodes
     /\ \E p \in Pools :
          /\ pool[p].st = "none" /\ \A o \in Pools : o < p => pool[o].st # "none"
          /\ \E r \in Added([NoPool EXCEPT !.st = "up"], call.size) : Fits(p, r) /\ Answered(p, Counted(r, call.size))
     /\ UNCHANGED shrunk

----------------------------------------------------------------------------
(* remove.go *)
Quiet == call' = NoCall
\* release() and removeNode(), for a node n that is listed
Release(m, s, n) ==
  LET p == CHOOSE p \in Up : n \in pool[p].nodes
      size == SizeOf(m, p)
      others == Present(m, p) \ {n}
      unclear == \/ others # {} /\ others \subseteq m[p].recent
                 \/ size <= 1 /\ m[p].crowded = "new"
      first == n \notin m[p].tried
      ask(op) == call' = [NoCall EXCEPT !.op = op, !.p = p, !.n = n, !.size = size, !.first = first]
  IN IF n \in m[p].deleted THEN Quiet /\ mem' = m
     ELSE IF size <= 1 /\ others = {} THEN ask("delpool") /\ mem' = m
     ELSE IF unclear THEN Quiet /\ mem' = m
     ELSE ask("delnode") /\ mem' = [m EXCEPT ![p].tried = @ \cup {n}, ![p].recent = IF first THEN @ \cup {n} ELSE @]

\* Delete, and what core does when it says not found
Delete1(c, m, s) ==
  /\ stuck' = s
  /\ IF claim[c].id \in Listed
     THEN Release(m, s, claim[c].id) /\ UNCHANGED claim
     ELSE Quiet /\ mem' = m /\ claim' = [claim EXCEPT ![c] = [st |-> "gone", id |-> None]]
  /\ UNCHANGED <<reg, vke, orphans, todo, restarts, seen>>
DeleteNow(c) == call = NoCall /\ claim[c].st = "deleting" /\ claim[c].id # None
Delete(c) == DeleteNow(c) /\ LET D(m, s) == Delete1(c, m, s) IN Look(D)

\* Garbage collection: Machines() and Reconcile.  What was seen without a
\* NodeClaim in the last pass too may have been so for the grace period.
Orphans(m) == UNION {{<<p, n>> : n \in Present(m, p) \ Held} \cup (IF Present(m, p) = {} THEN {<<p, None>>} ELSE {}) : p \in Up}
Keep(m, x) == IF x[2] = None THEN Wanting # {}
              ELSE x[2] \notin reg /\ (x[2] \in m[x[1]].doubtful \/ Wanting # {})
Ripe(m, s) == {x \in Orphans(m) \cap orphans :
              /\ Patient => CaughtUp(x[1])
              \* After StuckAfter, what was to be kept goes too.  By then a launch
              \* has taken what it could.
              /\ Keep(m, x) => (Patient => /\ pool[x[1]].old = {}
                                           /\ Wanting # {} => x[2] \notin Room(m, s, pool[x[1]], x[1]).free)}
GC1(m, s) ==
  /\ mem' = m /\ stuck' = s /\ orphans' = Orphans(m) /\ todo' \in {Ripe(m, s), {}} /\ Quiet
  /\ UNCHANGED <<claim, reg, vke, restarts, seen>>
GCNow == call = NoCall /\ todo = {} /\ Up # {}
GC == GCNow /\ Look(GC1)
CollectNext ==
  /\ call = NoCall
  /\ \E x \in todo : /\ todo' = todo \ {x}
                    /\ call' = [NoCall EXCEPT !.op = "collect", !.p = x[1], !.n = x[2]]
  /\ UNCHANGED <<claim, reg, vke, mem, stuck, orphans, restarts, seen>>
\* Collect(): looks once more under the lock
Collect1(m, s) ==
  /\ stuck' = s
  /\ IF call.n # None
     THEN IF call.n \in Listed \ Held THEN Release(m, s, call.n) ELSE Quiet /\ mem' = m
     ELSE /\ mem' = m
          /\ call' = IF call.p \in Up /\ pool[call.p].nodes = {} THEN [NoCall EXCEPT !.op = "delpool", !.p = call.p] ELSE NoCall
  /\ UNCHANGED <<claim, reg, vke, orphans, todo, restarts, seen>>
Collect == call.op = "collect" /\ Look(Collect1)

Used(ns) == \E c \in Claims : claim[c].st = "want" /\ claim[c].id \in ns
Same == call' = NoCall /\ UNCHANGED <<claim, reg, stuck, orphans, todo, restarts, dud, shrunk>>
\* VKE's answer.  It refuses what is not active yet, which is ErrPending.
Removed ==
  LET p == call.p
      n == call.n
      q == pool[p]
  IN \/ /\ call.op = "delnode" /\ n \notin q.nodes \ q.going /\ Same /\ UNCHANGED <<vke, mem, hurt>>
        \* What VKE says to a second deletion of a node is not known: not found
        \* (above), or accepted once more.
     \/ /\ call.op = "delnode" /\ n \in q.going /\ Same /\ UNCHANGED <<vke, hurt>>
        /\ mem' = [mem EXCEPT ![p].expect = Max(1, call.size - 1), ![p].deleted = @ \cup {n}]
     \/ /\ call.op = "delnode" /\ n \in q.pending \ q.going /\ Same /\ UNCHANGED <<vke, hurt>>
        /\ mem' = IF call.first THEN [mem EXCEPT ![p].tried = @ \ {n}, ![p].recent = @ \ {n}] ELSE mem
     \/ /\ call.op = "delnode" /\ n \in q.nodes \ (q.pending \cup q.going)
        /\ LET counted == n \notin q.old
               z == IF counted /\ q.real > 1 THEN q.real - 1 ELSE q.real
               \* VKE keeps a size of 1, and then the pool has no node
               l == IF counted /\ q.real = 1 THEN q.lost + 1 ELSE q.lost
           IN \E size \in IF Lag THEN {q.size, z} ELSE {z} :
              \E stays \in IF Lag THEN {TRUE, FALSE} ELSE {FALSE} :
                pool' = [pool EXCEPT ![p] = [@ EXCEPT !.real = z, !.size = size, !.lost = l, !.old = @ \ {n},
                           !.nodes = IF stays THEN @ ELSE @ \ {n}, !.going = IF stays THEN @ \cup {n} ELSE @]]
        /\ mem' = [mem EXCEPT ![p].expect = Max(1, call.size - 1), ![p].deleted = @ \cup {n}]
        /\ hurt' = (hurt \/ Used({n})) /\ Same /\ UNCHANGED <<next, breaks>>
     \/ /\ call.op = "delpool" /\ (q.st # "up" \/ q.pending # {} \/ q.coming > 0)
        /\ Same /\ UNCHANGED <<vke, mem, hurt>>
     \/ /\ call.op = "delpool" /\ q.st = "up" /\ q.pending = {}
        /\ pool' = [pool EXCEPT ![p] = [NoPool EXCEPT !.st = "gone"]] /\ mem' = [mem EXCEPT ![p] = NoMem]
        /\ hurt' = (hurt \/ Used(q.nodes)) /\ Same /\ UNCHANGED <<next, breaks>>

\* The controller starts again, with nothing remembered.
Restart ==
  /\ call = NoCall /\ restarts < MaxRestarts /\ restarts' = restarts + 1
  /\ mem' = [p \in Pools |-> [NoMem EXCEPT !.hold = p \in Up]] /\ stuck' = {} /\ orphans' = {} /\ todo' = {}
  /\ UNCHANGED <<claim, reg, vke, call, seen>>

----------------------------------------------------------------------------
(* Environment: Karpenter core and users *)
Core(c, to) == claim' = [claim EXCEPT ![c] = to] /\ UNCHANGED <<reg, vke, prov, seen>>
CoreCreates(c) == claim[c].st = "none" /\ Core(c, [st |-> "want", id |-> None])
CoreDeletes(c) == claim[c].st = "want" /\ Core(c, [claim[c] EXCEPT !.st = "deleting"])
\* Core finds the instance gone, or gives up on one that never registers.
CoreRetires(c) == /\ claim[c].st = "want" /\ claim[c].id # None
                  /\ claim[c].id \notin Listed \/ \E p \in Up : claim[c].id \in pool[p].bad
                  /\ Core(c, [claim[c] EXCEPT !.st = "deleting"])
CoreFinalizes(c) == claim[c].st = "deleting" /\ claim[c].id = None /\ Core(c, [st |-> "gone", id |-> None])
CoreRegisters(c) == /\ claim[c].st = "want" /\ claim[c].id \in Listed \ reg
                    /\ \A p \in Up : claim[c].id \notin pool[p].pending
                    /\ reg' = reg \cup {claim[c].id} /\ UNCHANGED <<claim, vke, prov, seen>>

(* Environment: VKE *)
Vke(p, q) == pool' = [pool EXCEPT ![p] = q] /\ next' = next + Card(q.nodes \ pool[p].nodes)
             /\ UNCHANGED <<claim, reg, prov, seen>>
Comes(p) == /\ p \in Up /\ pool[p].coming > 0
            /\ \E bad \in IF Bad /\ breaks < MaxBreaks THEN {{}, {next}} ELSE {{}} :
                 /\ breaks' = breaks + Card(bad)
                 /\ Vke(p, [pool[p] EXCEPT !.coming = @ - 1, !.nodes = @ \cup {next}, !.pending = @ \cup {next}, !.bad = @ \cup bad])
NeverComes(p) == /\ Lost /\ breaks < MaxBreaks /\ breaks' = breaks + 1 /\ p \in Up /\ pool[p].coming > 0
                 /\ Vke(p, [pool[p] EXCEPT !.coming = @ - 1, !.lost = @ + 1])
Counts(p) == p \in Up /\ pool[p].size # pool[p].real /\ UNCHANGED breaks /\ Vke(p, [pool[p] EXCEPT !.size = pool[p].real])
Leaves(p, n) == /\ p \in Up /\ n \in pool[p].going \cup pool[p].old /\ UNCHANGED breaks
                /\ Vke(p, [pool[p] EXCEPT !.nodes = @ \ {n}, !.going = @ \ {n}, !.old = @ \ {n}, !.pending = @ \ {n}, !.bad = @ \ {n}])
Activates(p, n) == p \in Up /\ n \in pool[p].pending \ pool[p].bad /\ UNCHANGED breaks /\ Vke(p, [pool[p] EXCEPT !.pending = @ \ {n}])
\* An instance is destroyed (it goes from the list, and another comes: seen on
\* 2026-12-30) or recycled (the other is listed beside it for a while: from
\* Vultr's documentation, not yet observed).
Breaks(p, n) ==
  /\ Replaced /\ breaks < MaxBreaks /\ breaks' = breaks + 1 /\ p \in Up /\ next + Promised <= NNodes
  /\ n \in pool[p].nodes \ (pool[p].going \cup pool[p].old)
  /\ LET destroyed == [pool[p] EXCEPT !.nodes = @ \ {n}, !.pending = @ \ {n}, !.bad = @ \ {n}]
         recycled  == [pool[p] EXCEPT !.old = @ \cup {n}]
     IN \/ Vke(p, [destroyed EXCEPT !.coming = @ + 1])
        \/ \E q \in Added(recycled, 1) : q.bad = pool[p].bad /\ Vke(p, q)

----------------------------------------------------------------------------
Provider == Launch \/ Launched \/ (\E c \in Claims : Delete(c)) \/ GC \/ CollectNext \/ Collect \/ Removed \/ Restart
Environment ==
  \/ \E c \in Claims : CoreCreates(c) \/ CoreDeletes(c) \/ CoreRetires(c) \/ CoreFinalizes(c) \/ CoreRegisters(c)
  \/ \E p \in Pools : \/ Comes(p) \/ NeverComes(p) \/ Counts(p)
                      \/ \E n \in Nodes : Leaves(p, n) \/ Activates(p, n) \/ Breaks(p, n)
Next == Provider \/ Environment
Spec == Init /\ [][Next]_vars

(* What must hold *)
OneNodeOneClaim == \A c, d \in Claims : c # d /\ claim[c].id # None => claim[c].id # claim[d].id
UsedNodesStay   == ~hurt
NeverShrinks    == ~shrunk
NoOutgoingNode  == ~dud
\* No node is asked for while enough of them are free or on their way.  The
\* replacement of a node that is still listed is left for the NodeClaim that
\* will lose that node.
Usable(p) == {n \in pool[p].nodes \ (pool[p].going \cup pool[p].old \cup pool[p].bad) : n \notin Held \cup reg}
OnTheWay == Sum([p \in Up |-> Max(0, pool[p].coming + Card(Usable(p)) - Card(pool[p].old))], Up)
NoneTooMany == [][call = NoCall /\ call'.op \in {"resize", "create"} => Card(call'.ws) > OnTheWay']_vars

(* Does everything settle in the end?  A step that stays possible, or becomes
   possible again and again, is taken at some time, and all times pass.      *)
Full(Do(_, _)) == LookWith(Do, MostLates, Gones(MostLates), Pends(MostLates))
\* What only happens a limited number of times needs no fairness of its own.
Finishes ==
  \/ \E c \in Claims : CoreRetires(c) \/ CoreFinalizes(c) \/ CoreRegisters(c)
  \/ \E p \in Pools : Comes(p) \/ Counts(p) \/ \E n \in Nodes : Leaves(p, n) \/ Activates(p, n)
Goes == Launched \/ Removed \/ (call.op = "collect" /\ Full(Collect1))
Fair ==
  /\ WF_vars(Finishes) /\ WF_vars(Goes)
  /\ SF_vars(LaunchNow /\ Full(Launch1)) /\ SF_vars(GCNow /\ Full(GC1) /\ todo' = Ripe(mem', stuck')) /\ SF_vars(CollectNext)
  /\ \A c \in Claims : SF_vars(DeleteNow(c) /\ LET D(m, s) == Delete1(c, m, s) IN Full(D))
FairSpec == Spec /\ Fair
Bads == UNION {pool[p].bad : p \in Up}
\* What VKE refuses to delete is left out: only Vultr can remove it.
Clean ==
  /\ Wanting = {}
  /\ \A c \in Claims : claim[c].st = "deleting" => claim[c].id \in Bads
  /\ \A p \in Up : pool[p].bad = {} => pool[p].nodes # {} /\ pool[p].nodes \subseteq Held
Settled == <>[]Clean
=============================================================================
