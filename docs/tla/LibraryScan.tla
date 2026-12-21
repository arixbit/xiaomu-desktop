----------------------------- MODULE LibraryScan -----------------------------
EXTENDS FiniteSets, Naturals

CONSTANTS Workers, SiteSlots, ScriptSlots, CacheOnlyAttempts
VARIABLES phase, script, cancelled, cache

vars == <<phase, script, cancelled, cache>>
Phases == {"queued", "site-slot", "executing", "joined"}
CacheStates == {"empty", "fresh", "upstream-failure", "admission-failure"}
SiteOwners == {w \in Workers : phase[w] \in {"site-slot", "executing"}}
ScriptOwners == {w \in Workers : script[w] /\ phase[w] = "executing"}
AllJoined == \A w \in Workers : phase[w] = "joined"

Init ==
    /\ phase = [w \in Workers |-> "queued"]
    /\ script \in [Workers -> BOOLEAN]
    /\ cancelled = FALSE
    /\ cache = "empty"

CacheHit(w) ==
    /\ ~cancelled
    /\ phase[w] = "queued"
    /\ cache /= "empty"
    /\ phase' = [phase EXCEPT ![w] = "joined"]
    /\ UNCHANGED <<script, cancelled, cache>>

ReserveSite(w) ==
    /\ ~cancelled
    /\ phase[w] = "queued"
    /\ cache = "empty"
    /\ Cardinality(SiteOwners) < SiteSlots
    /\ phase' = [phase EXCEPT ![w] = "site-slot"]
    /\ UNCHANGED <<script, cancelled, cache>>

StartSource(w) ==
    /\ ~cancelled
    /\ phase[w] = "site-slot"
    /\ ~script[w] \/ Cardinality(ScriptOwners) < ScriptSlots
    /\ phase' = [phase EXCEPT ![w] = "executing"]
    /\ UNCHANGED <<script, cancelled, cache>>

TimeoutAdmission(w) ==
    /\ ~cancelled
    /\ phase[w] \in {"queued", "site-slot"}
    /\ phase' = [phase EXCEPT ![w] = "joined"]
    /\ cache' = IF CacheOnlyAttempts THEN cache ELSE "admission-failure"
    /\ UNCHANGED <<script, cancelled>>

CompleteSource(w, ok) ==
    /\ phase[w] = "executing"
    /\ phase' = [phase EXCEPT ![w] = "joined"]
    /\ cache' = IF cancelled THEN cache ELSE IF ok THEN "fresh" ELSE "upstream-failure"
    /\ UNCHANGED <<script, cancelled>>

Cancel ==
    /\ ~cancelled
    /\ ~AllJoined
    /\ cancelled' = TRUE
    /\ UNCHANGED <<phase, script, cache>>

JoinCancelled(w) ==
    /\ cancelled
    /\ phase[w] /= "joined"
    /\ phase' = [phase EXCEPT ![w] = "joined"]
    /\ UNCHANGED <<script, cancelled, cache>>

ExpireCache ==
    /\ cache /= "empty"
    /\ cache' = "empty"
    /\ UNCHANGED <<phase, script, cancelled>>

Next ==
    \/ \E w \in Workers :
           CacheHit(w) \/ ReserveSite(w) \/ StartSource(w) \/ TimeoutAdmission(w) \/
           CompleteSource(w, TRUE) \/ CompleteSource(w, FALSE) \/ JoinCancelled(w)
    \/ Cancel
    \/ ExpireCache
    \/ /\ AllJoined
       /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ phase \in [Workers -> Phases]
    /\ script \in [Workers -> BOOLEAN]
    /\ cancelled \in BOOLEAN
    /\ cache \in CacheStates

WithinBudget ==
    /\ Cardinality(SiteOwners) <= SiteSlots
    /\ Cardinality(ScriptOwners) <= ScriptSlots

CooldownHasEvidence == cache /= "admission-failure"
CancellationJoins == cancelled ~> (AllJoined /\ SiteOwners = {} /\ ScriptOwners = {})

=============================================================================
