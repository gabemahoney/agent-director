------------------------------ MODULE OmtHold ------------------------------
(***************************************************************************)
(* b.n2z: b.omt's working hold with a numeric turn-end cut.                 *)
(* Derived from b.omt: tla/OmtHold.tla; provenance, reductions, bounds and   *)
(* source/provider composition are in README.md beside this module.        *)
(*                                                                         *)
(* ASSUMPTION: the host wall clock is nondecreasing. Tick can only advance; *)
(* any number of inserts/hook steps can share one millisecond. No clock    *)
(* rollback is modelled (MI decision 3, 2026-12-17).                         *)
(*                                                                         *)
(* Design="ms": strict precise ms cut, legacy whole-second fallback.      *)
(* Design="seconds": the old whole-second cut, even for precise rows.     *)
(* Design="fix": b.omt's unsafe pre-cut fix (read-time requests).          *)
(* Each of two main turns and the Claude child can have a proof in flight. *)
(* Start, candidate read and guarded write are separate actions.           *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS MaxTurns, PreciseRows, Design, SlowReads, EndKinds, Probe

Main == 1 .. MaxTurns
SR == MaxTurns + 1
R == 1 .. SR
Times == 0 .. 3
Second(t) == t \div 3

ASSUME MaxTurns = 2
ASSUME PreciseRows \subseteq R
ASSUME Design \in {"ms", "seconds", "fix"}
ASSUME SlowReads \in BOOLEAN
ASSUME EndKinds \subseteq {"stop", "idle"} /\ EndKinds # {}

VARIABLES now, turn, main, sub, req, lastID, proven, rs, hooks,
          mainEligible, missed, badCut, hit

vars == <<now, turn, main, sub, req, lastID, proven, rs, hooks,
          mainEligible, missed, badCut, hit>>

EmptyRequest == [stage |-> "none", at |-> 0, id |-> 0]
EmptyHook(phase) == [phase |-> phase, kind |-> "none", start |-> 0,
                     startID |-> 0, readID |-> 0, ceiling |-> 0, valid |-> TRUE]
StartedHook(kind) == [phase |-> "started", kind |-> kind, start |-> now,
                      startID |-> lastID, readID |-> 0, ceiling |-> 0,
                      valid |-> TRUE]
Recorded == {r \in R : req[r].stage # "none"}
Holding(pv) == Recorded \ pv
MayShow == \E r \in R : req[r].stage = "open"
Mark(events) == hit' = (hit \/ Probe \in events)

(* A row with no child identity still needs durable main eligibility.     *)
(* Only the Claude child's own SubagentStop can select the child's row.   *)
OwnerMatches(h, r) == IF h = SR THEN r = SR
                      ELSE r \in Main /\ r \in mainEligible
MsCut(h, r) == IF r \in PreciseRows THEN req[r].at < hooks[h].start
               ELSE Second(req[r].at) < Second(hooks[h].start)
TimeCut(h, r) == CASE Design = "fix" -> TRUE
                  [] Design = "seconds" -> Second(req[r].at) < Second(hooks[h].start)
                  [] OTHER -> MsCut(h, r)
Candidates(h) == {r \in Recorded \ proven : OwnerMatches(h, r) /\ TimeCut(h, r)}
MaxID(S) == IF S = {} THEN 0
            ELSE CHOOSE n \in {req[r].id : r \in S} : \A r \in S : req[r].id <= n
Covered(h) == {r \in Candidates(h) : req[r].id <= hooks[h].ceiling}

(* Independent observer: what an eligible precise row present at the read *)
(* is owed when a valid write completes. It deliberately does not use     *)
(* TimeCut, Candidates or the implementation's matching-ID ceiling: that *)
(* would make the seconds control vacuously pass when its read is empty.  *)
SameSecondDue(h) ==
    {r \in Recorded : /\ OwnerMatches(h, r) /\ r \in PreciseRows
                       /\ req[r].id <= hooks[h].readID
                       /\ req[r].at < hooks[h].start
                       /\ Second(req[r].at) = Second(hooks[h].start)}

WorkWrite == rs' = IF Holding(proven) = {} THEN "working" ELSE rs

Init ==
    /\ now = 0 /\ turn = 0 /\ main = "idle" /\ sub = "none"
    /\ req = [r \in R |-> EmptyRequest] /\ lastID = 0 /\ proven = {}
    /\ rs = "waiting" /\ hooks = [h \in R |-> EmptyHook("none")]
    /\ mainEligible \in SUBSET Main
    /\ missed = FALSE /\ badCut = FALSE /\ hit = FALSE

Tick ==
    /\ now < 3 /\ now' = now + 1
    /\ UNCHANGED <<turn, main, sub, req, lastID, proven, rs, hooks,
                   mainEligible, missed, badCut, hit>>

(* A new main turn may overtake the previous end hook's read or write.    *)
TurnStart ==
    /\ main = "idle" /\ turn < MaxTurns
    /\ SlowReads \/ (\A h \in Main : hooks[h].phase \in {"none", "done"})
    /\ turn' = turn + 1 /\ main' = "turn"
    /\ WorkWrite
    /\ UNCHANGED <<now, sub, req, lastID, proven, hooks, mainEligible, missed, badCut, hit>>

MainWork ==
    /\ main = "turn" /\ req[turn].stage # "open"
    /\ WorkWrite
    /\ UNCHANGED <<now, turn, main, sub, req, lastID, proven, hooks,
                   mainEligible, missed, badCut, hit>>

SubStart ==
    /\ sub = "none" /\ main = "turn" /\ sub' = "run"
    /\ UNCHANGED <<now, turn, main, req, lastID, proven, rs, hooks,
                   mainEligible, missed, badCut, hit>>

SubWork ==
    /\ sub = "run" /\ req[SR].stage # "open"
    /\ WorkWrite
    /\ UNCHANGED <<now, turn, main, sub, req, lastID, proven, hooks,
                   mainEligible, missed, badCut, hit>>

(* Insert and check_permission are one transaction, time sampled under   *)
(* its write lock. The numeric id increases in actual insertion order;   *)
(* the background child's id need not be greater than the main rows'.    *)
Ask(r) ==
    /\ req[r].stage = "none"
    /\ IF r = SR THEN sub = "run" ELSE main = "turn" /\ r = turn
    /\ req' = [req EXCEPT ![r] = [stage |-> "open", at |-> now, id |-> lastID + 1]]
    /\ lastID' = lastID + 1 /\ rs' = "check_permission"
    /\ UNCHANGED <<now, turn, main, sub, proven, hooks, mainEligible, missed, badCut, hit>>

(* Human allow/deny: the dialog is gone, but the store can still hold.    *)
(* Relay ack, pane close and tool proof are omitted: see the reduction.  *)
Answer(r) ==
    /\ req[r].stage = "open"
    /\ req' = [req EXCEPT ![r].stage = "answered"]
    /\ UNCHANGED <<now, turn, main, sub, lastID, proven, rs, hooks,
                   mainEligible, missed, badCut, hit>>

(* End receipt captures start before another main turn can begin. A Stop *)
(* or idle Notification is then free to wait arbitrarily at either step. *)
MainEnd(kind) ==
    /\ main = "turn" /\ req[turn].stage # "open"
    /\ main' = "idle"
    /\ hooks' = [hooks EXCEPT ![turn] = StartedHook(kind)]
    /\ UNCHANGED <<now, turn, sub, req, lastID, proven, rs,
                   mainEligible, missed, badCut, hit>>

SubagentStop ==
    /\ sub = "run" /\ req[SR].stage # "open"
    /\ sub' = "done" /\ hooks' = [hooks EXCEPT ![SR] = StartedHook("child")]
    /\ UNCHANGED <<now, turn, main, req, lastID, proven, rs,
                   mainEligible, missed, badCut, hit>>

ReadCandidates(h) ==
    /\ hooks[h].phase = "started"
    /\ hooks' = [hooks EXCEPT ![h].phase = "read", ![h].readID = lastID,
                              ![h].ceiling = MaxID(Candidates(h))]
    /\ Mark(IF hooks[h].kind = "idle" /\ lastID > hooks[h].startID
            THEN {"slow_read"} ELSE {})
    /\ UNCHANGED <<now, turn, main, sub, req, lastID, proven, rs,
                   mainEligible, missed, badCut>>

(* Abstract a lost/current-turn/launch gate between read and write.       *)
(* It can only revoke authority, never grant it.                          *)
Invalidate(h) ==
    /\ hooks[h].phase \in {"started", "read"} /\ hooks[h].valid
    /\ hooks' = [hooks EXCEPT ![h].valid = FALSE]
    /\ UNCHANGED <<now, turn, main, sub, req, lastID, proven, rs,
                   mainEligible, missed, badCut, hit>>

WriteProof(h) ==
    /\ hooks[h].phase = "read"
    /\ LET added == IF hooks[h].valid THEN Covered(h) ELSE {}
           pv == proven \cup added
           observed == {r \in Recorded \ proven : req[r].id <= hooks[h].readID}
           due == SameSecondDue(h) \ proven
           equal == {r \in observed : OwnerMatches(h, r) /\ r \in PreciseRows
                                      /\ req[r].at = hooks[h].start}
           legacy == {r \in observed : OwnerMatches(h, r) /\ r \notin PreciseRows
                                       /\ Second(req[r].at) = Second(hooks[h].start)}
           later == {r \in observed : OwnerMatches(h, r) /\ r \in PreciseRows
                                      /\ req[r].at > hooks[h].start
                                      /\ Second(req[r].at) = Second(hooks[h].start)}
           prior == {r \in added : Second(req[r].at) < Second(hooks[h].start)}
           excluded == {r \in observed : r \in Main /\ r \notin mainEligible}
       IN /\ proven' = pv
          (* Parenthesize the complete Boolean RHS: an outer disjunction *)
          (* could otherwise leave the primed observer unassigned.       *)
          /\ missed' = (missed \/ (hooks[h].valid /\ ~(due \subseteq pv)))
          /\ badCut' = (badCut \/ (\E r \in added :
                 \/ ~hooks[h].valid \/ ~OwnerMatches(h, r) \/ ~MsCut(h, r)
                 \/ req[r].id > hooks[h].ceiling \/ req[r].id > hooks[h].readID))
          /\ rs' = IF ~hooks[h].valid \/ hooks[h].kind = "child" THEN rs
                    ELSE IF hooks[h].kind = "stop" THEN "waiting"
                    ELSE IF rs = "working" \/ (rs = "check_permission" /\ Holding(pv) = {})
                         THEN "waiting" ELSE rs
          /\ Mark((IF hooks[h].valid /\ due # {} /\ due \subseteq pv
                   THEN {IF h = SR THEN "child_release" ELSE "main_release"} ELSE {})
                   \cup (IF hooks[h].valid /\ equal # {} /\ equal \cap pv = {}
                         THEN {"equal_held"} ELSE {})
                   \cup (IF hooks[h].valid /\ legacy # {} /\ legacy \cap pv = {}
                         THEN {"legacy_held"} ELSE {})
                   \cup (IF hooks[h].valid /\ later # {} /\ later \cap pv = {}
                         THEN {"later_held"} ELSE {})
                   \cup (IF prior # {} THEN {"prior_second_release"} ELSE {})
                   \cup (IF h \in Main /\ hooks[h].valid /\ excluded # {}
                               /\ excluded \cap pv = {} THEN {"ineligible_held"} ELSE {})
                   \cup (IF hooks[h].valid /\ lastID > hooks[h].readID
                         THEN {"write_race"} ELSE {})
                   \cup (IF ~hooks[h].valid THEN {"gate_revoked"} ELSE {}))
    /\ hooks' = [hooks EXCEPT ![h] = EmptyHook("done")]
    /\ UNCHANGED <<now, turn, main, sub, req, lastID, mainEligible>>

(* Proof and the later state write are not one product transaction. A    *)
(* working writer can run immediately after proof; WorkWrite also models *)
(* that window before the end hook's non-working state write.            *)
Reconcile ==
    /\ rs = "check_permission" /\ Holding(proven) = {}
    /\ rs' = "working"
    /\ UNCHANGED <<now, turn, main, sub, req, lastID, proven, hooks,
                   mainEligible, missed, badCut, hit>>

Next ==
    \/ Tick \/ TurnStart \/ MainWork \/ SubStart \/ SubWork
    \/ \E r \in R : Ask(r) \/ Answer(r)
    \/ \E kind \in EndKinds : MainEnd(kind)
    \/ SubagentStop
    \/ \E h \in R : ReadCandidates(h) \/ Invalidate(h) \/ WriteProof(h)
    \/ Reconcile

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ now \in Times /\ turn \in 0 .. MaxTurns
    /\ main \in {"idle", "turn"} /\ sub \in {"none", "run", "done"}
    /\ rs \in {"waiting", "working", "check_permission"}
    /\ req \in [R -> [stage : {"none", "open", "answered"}, at : Times, id : 0 .. SR]]
    /\ lastID \in 0 .. SR /\ proven \subseteq Recorded /\ mainEligible \subseteq Main
    /\ hooks \in [R -> [phase : {"none", "started", "read", "done"},
                         kind : {"none", "stop", "idle", "child"}, start : Times,
                         startID : 0 .. SR, readID : 0 .. SR, ceiling : 0 .. SR,
                         valid : BOOLEAN]]
    /\ missed \in BOOLEAN /\ badCut \in BOOLEAN /\ hit \in BOOLEAN

WorkingTrue == rs = "working" => ~MayShow
ProofSafe == \A r \in proven : req[r].stage = "answered"
CutRespected == ~badCut
SameSecondReleased == ~missed
NeverHit == ~hit
=============================================================================
