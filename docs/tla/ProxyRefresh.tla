---------------------------- MODULE ProxyRefresh ----------------------------
EXTENDS FiniteSets, Naturals

CONSTANTS Requests, CoalesceRefresh
VARIABLES state, fresh, urlVersion, headerVersion, reply

vars == <<state, fresh, urlVersion, headerVersion, reply>>
Phases == {"pending", "waiting", "owner", "cancelled-owner", "done"}
Owners == {r \in Requests : state[r] \in {"owner", "cancelled-owner"}}
AllDone == \A r \in Requests : state[r] = "done"

Init ==
    /\ state = [r \in Requests |-> "pending"]
    /\ fresh = FALSE
    /\ urlVersion = 0
    /\ headerVersion = 0
    /\ reply = [r \in Requests |-> <<0, 0>>]

Invoke(r) ==
    /\ state[r] = "pending"
    /\ IF fresh
       THEN /\ state' = [state EXCEPT ![r] = "done"]
            /\ reply' = [reply EXCEPT ![r] = <<urlVersion, headerVersion>>]
       ELSE /\ state' = [state EXCEPT
                  ![r] = IF CoalesceRefresh /\ Owners /= {} THEN "waiting" ELSE "owner"]
            /\ UNCHANGED reply
    /\ UNCHANGED <<fresh, urlVersion, headerVersion>>

Finish(r, success) ==
    /\ state[r] = "owner"
    /\ state' = [w \in Requests |->
                  IF w = r \/ state[w] = "waiting" THEN "done" ELSE state[w]]
    /\ IF success
       THEN /\ urlVersion' = urlVersion + 1
            /\ headerVersion' = headerVersion + 1
            /\ fresh' = TRUE
            /\ reply' = [w \in Requests |-> IF w = r \/ state[w] = "waiting"
                            THEN <<urlVersion + 1, headerVersion + 1>> ELSE reply[w]]
       ELSE /\ UNCHANGED <<fresh, urlVersion, headerVersion, reply>>

Cancel(r) ==
    /\ state[r] /= "done"
    /\ state[r] /= "cancelled-owner"
    /\ state' = [state EXCEPT ![r] = IF @ = "owner" THEN "cancelled-owner" ELSE "done"]
    /\ UNCHANGED <<fresh, urlVersion, headerVersion, reply>>

ReleaseCancelled(r) ==
    /\ state[r] = "cancelled-owner"
    /\ state' = [w \in Requests |-> CASE w = r -> "done"
                                    [] state[w] = "waiting" -> "pending"
                                    [] OTHER -> state[w]]
    /\ UNCHANGED <<fresh, urlVersion, headerVersion, reply>>

Expire ==
    /\ fresh
    /\ fresh' = FALSE
    /\ UNCHANGED <<state, urlVersion, headerVersion, reply>>

Next ==
    \/ \E r \in Requests :
          Invoke(r) \/ Finish(r, TRUE) \/ Finish(r, FALSE) \/ Cancel(r) \/ ReleaseCancelled(r)
    \/ Expire
    \/ /\ AllDone
       /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ state \in [Requests -> Phases]
    /\ fresh \in BOOLEAN
    /\ urlVersion \in 0..Cardinality(Requests)
    /\ headerVersion \in 0..Cardinality(Requests)
    /\ reply \in [Requests -> ((0..Cardinality(Requests)) \X (0..Cardinality(Requests)))]

SingleOwner == Cardinality(Owners) <= 1
WaitingHasOwner == (\E r \in Requests : state[r] = "waiting") => Owners /= {}
ConsistentSnapshot ==
    /\ urlVersion = headerVersion
    /\ \A r \in Requests : reply[r][1] = reply[r][2]
RequestsFinish == <> AllDone

=============================================================================
