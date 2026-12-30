------------------------------ MODULE Settles ------------------------------
(* Does everything settle in the end?  The same steps as SharedPools, with the
   assumption that a step which stays possible is taken at some time, and that
   garbage collection picks whatever it keeps finding.  There is a bound on
   faults, takeovers and nodes, so in the end the environment is quiet.     *)
EXTENDS SharedPools

GCPicks == GCLooked /\ pc'[GC] = "lock"
Fair ==
  /\ \A x \in Callers :
       /\ WF_vars(\E k \in Kinds : CreateStart(x, k)) /\ WF_vars(DeleteStart(x)) /\ SF_vars(LockLaunch(x))
       /\ WF_vars(Reconsider(x)) /\ WF_vars(Serve(x)) /\ WF_vars(Served(x))
       /\ WF_vars(CreateReturn(x)) /\ WF_vars(DeleteLooked(x))
  /\ \A c \in Claims : WF_vars(CoreRecords(c)) /\ WF_vars(CoreFinalizes(c))
  /\ \A x \in Procs :
       /\ SF_vars(LockPool(x)) /\ WF_vars(ListPools(x)) /\ WF_vars(ListNodes(x)) /\ WF_vars(ListClaims(x))
       /\ WF_vars(Merge(x)) /\ WF_vars(Remove(x)) /\ WF_vars(Removed(x)) /\ WF_vars(VkeDoes(x))
  /\ WF_vars(GCStart) /\ WF_vars(GCLooked) /\ SF_vars(GCPicks)
  /\ \A p \in Pools : WF_vars(ExpectLapses(p)) /\ WF_vars(RefusalLapses(p)) /\ WF_vars(Settles(p))
  /\ WF_vars(\E r \in late : VkeDoesLate(r) \/ VkeNeverDoes(r))
  /\ WF_vars(\E w \in oldWrites : OldWriteLands(w))
FairSpec == Spec /\ Fair

Clean ==
  /\ \A c \in Claims : claim[c].st = "want" => claim[c].id \in Live
  /\ \A c \in Claims : claim[c].st # "deleting"
  /\ \A n \in Live : \E c \in Claims : claim[c].id = n
  /\ \A p \in Pools : pool[p].st = "up" => pool[p].nodes # {}
Settled == <>[]Clean
=============================================================================
