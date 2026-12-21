------------------------- MODULE PlaybackRouteWalk --------------------------
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS NumRoutes, MaxHops, Deadline, CarryResolveHops

Routes == 1..NumRoutes
Phases == {"resolve", "open", "startup", "ready", "auth", "failed", "canceled"}
AttemptPhases == {"resolve", "open", "startup"}

VARIABLES phase, tried, hops, fromSaved, timeLeft

vars == <<phase, tried, hops, fromSaved, timeLeft>>

Init ==
    /\ phase = "resolve"
    /\ tried = <<1>>
    /\ hops = 0
    /\ fromSaved \in BOOLEAN
    /\ timeLeft = Deadline

Used == {tried[i] : i \in 1..Len(tried)}

Alternate(route) ==
    /\ route \in Routes \ Used
    /\ timeLeft > 0
    /\ hops < MaxHops
    /\ phase' = "resolve"
    /\ tried' = Append(tried, route)
    /\ hops' = hops + 1
    /\ UNCHANGED <<fromSaved, timeLeft>>

Failure ==
    /\ phase \in AttemptPhases
    /\ IF timeLeft > 0 /\ hops < MaxHops /\ Routes \ Used # {}
       THEN \E route \in Routes : Alternate(route)
       ELSE /\ phase' = "failed"
            /\ UNCHANGED <<tried, hops, fromSaved, timeLeft>>

(* A saved episode resolves alternate URLs before arming the startup walk. *)
Resolved ==
    /\ phase = "resolve"
    /\ timeLeft > 0
    /\ phase' = "open"
    /\ hops' = IF fromSaved /\ ~CarryResolveHops THEN 0 ELSE hops
    /\ fromSaved' = FALSE
    /\ UNCHANGED <<tried, timeLeft>>

Opened ==
    /\ phase = "open"
    /\ phase' = "startup"
    /\ UNCHANGED <<tried, hops, fromSaved, timeLeft>>

PlayReady ==
    /\ phase = "startup"
    /\ phase' = "ready"
    /\ UNCHANGED <<tried, hops, fromSaved, timeLeft>>

NeedsAuth ==
    /\ phase = "resolve"
    /\ timeLeft > 0
    /\ phase' = "auth"
    /\ UNCHANGED <<tried, hops, fromSaved, timeLeft>>

Cancel ==
    /\ phase \in AttemptPhases
    /\ phase' = "canceled"
    /\ UNCHANGED <<tried, hops, fromSaved, timeLeft>>

Tick ==
    /\ phase \in AttemptPhases
    /\ timeLeft > 0
    /\ timeLeft' = timeLeft - 1
    /\ UNCHANGED <<phase, tried, hops, fromSaved>>

Next == Failure \/ Resolved \/ Opened \/ PlayReady \/ NeedsAuth \/ Cancel \/ Tick

(* With an active UI/backend that eventually processes a transition, the bounded
   walk either shows the video or stops. A permanently stalled UI is outside this property. *)
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ phase \in Phases
    /\ tried \in Seq(Routes)
    /\ hops \in 0..MaxHops
    /\ fromSaved \in BOOLEAN
    /\ timeLeft \in 0..Deadline

NoRepeat == Cardinality(Used) = Len(tried)
HopBudget == Len(tried) <= MaxHops + 1
EventuallySettled == <>(phase \notin AttemptPhases)
=============================================================================
