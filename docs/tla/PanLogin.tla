------------------------------ MODULE PanLogin ------------------------------
EXTENDS Naturals

CONSTANTS MaxSessions, Repaired
Providers == {"A", "B"}
Ids == 1..MaxSessions
NoSession == 0

VARIABLES started, current, phase, provider, candidate, signedIn, preference,
          pending, revoked, appClosed, staleEffect
vars == <<started, current, phase, provider, candidate, signedIn, preference,
          pending, revoked, appClosed, staleEffect>>

Init ==
    /\ started = 0
    /\ current = NoSession
    /\ phase = [id \in Ids |-> "Idle"]
    /\ provider = [id \in Ids |-> "A"]
    /\ candidate = [id \in Ids |-> [accounts |-> {}, pref |-> "auto"]]
    /\ signedIn = {"A"}
    /\ preference = "auto"
    /\ pending = {}
    /\ revoked = {}
    /\ appClosed = FALSE
    /\ staleEffect = FALSE

DropActive == IF current = NoSession THEN phase
              ELSE [phase EXCEPT ![current] = "Closed"]

Start(p) ==
    /\ ~appClosed
    /\ started < MaxSessions
    /\ started' = started + 1
    /\ current' = started'
    /\ phase' = [DropActive EXCEPT ![started'] = "Polling"]
    /\ provider' = [provider EXCEPT ![started'] = p]
    /\ UNCHANGED <<candidate, signedIn, preference, pending, revoked, appClosed, staleEffect>>

Check(id) ==
    /\ current = id
    /\ phase[id] = "Polling"
    /\ phase' = [phase EXCEPT ![id] = "Checking"]
    /\ candidate' = [candidate EXCEPT ![id] =
                        [accounts |-> signedIn \cup {provider[id]}, pref |-> preference]]
    /\ UNCHANGED <<started, current, provider, signedIn, preference, pending, revoked,
                   appClosed, staleEffect>>

CheckFailed(id) ==
    /\ current = id
    /\ phase[id] = "Checking"
    /\ phase' = [phase EXCEPT ![id] = "Polling"]
    /\ UNCHANGED <<started, current, provider, candidate, signedIn, preference,
                   pending, revoked, appClosed, staleEffect>>

QueueSuccess(id) ==
    /\ current = id
    /\ phase[id] = "Checking"
    /\ phase' = [phase EXCEPT ![id] = "Verified"]
    /\ pending' = pending \cup {id}
    /\ UNCHANGED <<started, current, provider, candidate, signedIn, preference,
                   revoked, appClosed, staleEffect>>

Publish(id) ==
    LET apply == ~appClosed /\ current = id /\ (phase[id] = "Verified" \/ ~Repaired)
        accounts == IF Repaired THEN signedIn \cup {provider[id]} ELSE candidate[id].accounts
        pref == IF Repaired THEN preference ELSE candidate[id].pref
    IN /\ id \in pending
       /\ pending' = pending \ {id}
       /\ current' = IF apply THEN NoSession ELSE current
       /\ phase' = IF apply THEN [phase EXCEPT ![id] = "Closed"] ELSE phase
       /\ signedIn' = IF apply THEN accounts ELSE signedIn
       /\ preference' = IF apply THEN pref ELSE preference
       /\ staleEffect' = (staleEffect \/
             (apply /\ (phase[id] # "Verified" \/ id \in revoked \/
                        accounts # (signedIn \cup {provider[id]}) \/ pref # preference)))
       /\ UNCHANGED <<started, provider, candidate, revoked, appClosed>>

NativeClose(id) ==
    /\ current = id
    /\ phase[id] \in {"Polling", "Checking", "Verified", "Expired"}
    /\ phase' = [phase EXCEPT ![id] = "Canceled"]
    /\ UNCHANGED <<started, current, provider, candidate, signedIn, preference,
                   pending, revoked, appClosed, staleEffect>>

Deadline(id) ==
    /\ current = id
    /\ phase[id] \in {"Polling", "Checking", "Verified"}
    /\ phase' = [phase EXCEPT ![id] = "Expired"]
    /\ UNCHANGED <<started, current, provider, candidate, signedIn, preference,
                   pending, revoked, appClosed, staleEffect>>

Detach(id) ==
    /\ current = id
    /\ phase[id] \in (IF Repaired THEN {"Canceled", "Expired"} ELSE {"Canceled"})
    /\ current' = NoSession
    /\ phase' = DropActive
    /\ UNCHANGED <<started, provider, candidate, signedIn, preference,
                   pending, revoked, appClosed, staleEffect>>

Logout(p) ==
    LET sameProvider == current # NoSession /\ provider[current] = p
        endsLogin == Repaired /\ sameProvider
    IN /\ ~appClosed
       /\ p \in signedIn
       /\ signedIn' = signedIn \ {p}
       /\ current' = IF endsLogin THEN NoSession ELSE current
       /\ phase' = IF endsLogin THEN DropActive ELSE phase
       /\ revoked' = IF sameProvider THEN revoked \cup {current} ELSE revoked
       /\ UNCHANGED <<started, provider, candidate, preference, pending, revoked, appClosed, staleEffect>>

ChangePreference ==
    /\ ~appClosed
    /\ preference' = IF preference = "auto" THEN "4k" ELSE "auto"
    /\ UNCHANGED <<started, current, phase, provider, candidate, signedIn,
                   pending, revoked, appClosed, staleEffect>>

CloseApp ==
    /\ ~appClosed
    /\ appClosed' = TRUE
    /\ current' = NoSession
    /\ phase' = DropActive
    /\ UNCHANGED <<started, provider, candidate, signedIn, preference, pending, revoked, staleEffect>>

Next ==
    \/ \E p \in Providers : Start(p) \/ Logout(p)
    \/ \E id \in Ids : Check(id) \/ CheckFailed(id) \/ QueueSuccess(id) \/
                        Publish(id) \/ NativeClose(id) \/ Deadline(id) \/ Detach(id)
    \/ ChangePreference
    \/ CloseApp

Spec == Init /\ [][Next]_vars /\ (\A id \in Ids : WF_vars(Detach(id)))

TypeOK ==
    /\ started \in 0..MaxSessions
    /\ current \in {NoSession} \cup Ids
    /\ phase \in [Ids -> {"Idle", "Polling", "Checking", "Verified", "Canceled", "Expired", "Closed"}]
    /\ provider \in [Ids -> Providers]
    /\ candidate \in [Ids -> [accounts : SUBSET Providers, pref : {"auto", "4k"}]]
    /\ signedIn \subseteq Providers
    /\ preference \in {"auto", "4k"}
    /\ pending \subseteq Ids
    /\ revoked \subseteq Ids
    /\ appClosed \in BOOLEAN
    /\ staleEffect \in BOOLEAN

SingleOwner ==
    /\ appClosed => current = NoSession
    /\ \A id \in Ids : id # current => phase[id] \in {"Idle", "Closed"}

CurrentLoginOnly == ~staleEffect

EndedSessionDetaches ==
    \A id \in Ids : (phase[id] \in {"Canceled", "Expired"}) ~> (current # id)

=============================================================================
