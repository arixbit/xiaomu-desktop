------------------------- MODULE PlaybackRouteWalk --------------------------
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS NumRoutes, MaxHops, MaxMidRecoveries, Deadline, CarryResolveHops

Routes == 1..NumRoutes
Phases == {
    "resolve", "open", "startup", "ready", "refresh", "countdown",
    "suppressed", "reverted", "auth", "failed", "canceled"
}
AttemptPhases == {"resolve", "open", "startup", "refresh", "countdown"}

VARIABLES phase, tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft

vars == <<phase, tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

Init ==
    /\ phase = "resolve"
    /\ tried = <<1>>
    /\ hops = 0
    /\ midCount = 0
    /\ refreshed = FALSE
    /\ suppressed = FALSE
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
    /\ UNCHANGED <<midCount, refreshed, suppressed, fromSaved, timeLeft>>

Failure ==
    /\ phase \in {"resolve", "open", "startup"}
    /\ IF timeLeft > 0 /\ hops < MaxHops /\ Routes \ Used # {}
       THEN \E route \in Routes : Alternate(route)
       ELSE /\ phase' = "failed"
            /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

(* A saved episode resolves alternate URLs before arming the startup walk. *)
Resolved ==
    /\ phase = "resolve"
    /\ timeLeft > 0
    /\ phase' = "open"
    /\ hops' = IF fromSaved /\ ~CarryResolveHops THEN 0 ELSE hops
    /\ fromSaved' = FALSE
    /\ UNCHANGED <<tried, midCount, refreshed, suppressed, timeLeft>>

Opened ==
    /\ phase = "open"
    /\ phase' = "startup"
    /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

PlayReady ==
    /\ phase = "startup"
    /\ phase' = "ready"
    /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

MidPlaybackError ==
    /\ phase = "ready"
    /\ ~suppressed
    /\ IF ~refreshed
       THEN /\ phase' = "refresh"
            /\ refreshed' = TRUE
            /\ UNCHANGED <<tried, hops, midCount, suppressed, fromSaved, timeLeft>>
       ELSE IF midCount < MaxMidRecoveries /\ Routes \ Used # {}
            THEN /\ phase' = "countdown"
                 /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>
            ELSE /\ phase' = "failed"
                 /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

RefreshSucceeded ==
    /\ phase = "refresh"
    /\ phase' = "ready"
    /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

RefreshFailed ==
    /\ phase = "refresh"
    /\ IF ~suppressed /\ midCount < MaxMidRecoveries /\ Routes \ Used # {}
       THEN /\ phase' = "countdown"
            /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>
       ELSE /\ phase' = "failed"
            /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

CountdownRecover ==
    /\ phase = "countdown"
    /\ phase' = "ready"
    /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

CountdownCancel ==
    /\ phase = "countdown"
    /\ phase' = "suppressed"
    /\ suppressed' = TRUE
    /\ UNCHANGED <<tried, hops, midCount, refreshed, fromSaved, timeLeft>>

CountdownExecute ==
    /\ phase = "countdown"
    /\ midCount < MaxMidRecoveries
    /\ hops < MaxHops
    /\ Routes \ Used # {}
    /\ \E route \in Routes \ Used :
        /\ phase' = "resolve"
        /\ tried' = Append(tried, route)
        /\ hops' = hops + 1
        /\ midCount' = midCount + 1
        /\ timeLeft' = Deadline
        /\ UNCHANGED <<refreshed, suppressed, fromSaved>>

RevertFromReady ==
    /\ phase = "ready"
    /\ hops > 0
    /\ phase' = "reverted"
    /\ suppressed' = TRUE
    /\ UNCHANGED <<tried, hops, midCount, refreshed, fromSaved, timeLeft>>

NeedsAuth ==
    /\ phase \in {"resolve", "refresh"}
    /\ timeLeft > 0
    /\ phase' = "auth"
    /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

Cancel ==
    /\ phase \in AttemptPhases
    /\ phase' = "canceled"
    /\ UNCHANGED <<tried, hops, midCount, refreshed, suppressed, fromSaved, timeLeft>>

Tick ==
    /\ phase \in {"resolve", "open", "startup"}
    /\ timeLeft > 0
    /\ timeLeft' = timeLeft - 1
    /\ UNCHANGED <<phase, tried, hops, midCount, refreshed, suppressed, fromSaved>>

Next ==
    \/ Failure
    \/ Resolved
    \/ Opened
    \/ PlayReady
    \/ MidPlaybackError
    \/ RefreshSucceeded
    \/ RefreshFailed
    \/ CountdownRecover
    \/ CountdownCancel
    \/ CountdownExecute
    \/ RevertFromReady
    \/ NeedsAuth
    \/ Cancel
    \/ Tick

(* With an active UI/backend that eventually processes a transition, the bounded
   walk either shows the video or stops. A permanently stalled UI is outside this property. *)
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ phase \in Phases
    /\ tried \in Seq(Routes)
    /\ hops \in 0..MaxHops
    /\ midCount \in 0..MaxMidRecoveries
    /\ refreshed \in BOOLEAN
    /\ suppressed \in BOOLEAN
    /\ fromSaved \in BOOLEAN
    /\ timeLeft \in 0..Deadline

NoRepeat == Cardinality(Used) = Len(tried)
HopBudget == Len(tried) <= MaxHops + 1
MidRecoveryBounded == midCount <= MaxMidRecoveries
EventuallySettled == <>(phase \notin AttemptPhases)
=============================================================================
