-------------------------- MODULE RuntimeConfigRead --------------------------
EXTENDS FiniteSets, Naturals

CONSTANT Readers
VARIABLES current, last, state, assigned, flight

vars == <<current, last, state, assigned, flight>>
Generations == 1..Cardinality(Readers)
IDs == {0} \cup Generations
ReaderStates == {"ready", "waiting", "cancelled", "success", "failed"}
FlightStates == {"unused", "running", "cancelling", "discarded", "success", "failed"}
Waiters(id) == {r \in Readers : state[r] = "waiting" /\ assigned[r] = id}
Finished == \A r \in Readers : state[r] \in {"cancelled", "success", "failed"}
Quiescent == Finished /\ \A id \in Generations : flight[id] \notin {"running", "cancelling"}

Init ==
    /\ current = 0
    /\ last = 0
    /\ state = [r \in Readers |-> "ready"]
    /\ assigned = [r \in Readers |-> 0]
    /\ flight = [id \in Generations |-> "unused"]

Read(r) ==
    /\ state[r] = "ready"
    /\ state' = [state EXCEPT ![r] = "waiting"]
    /\ IF current = 0
       THEN /\ last < Cardinality(Readers)
            /\ last' = last + 1
            /\ current' = last + 1
            /\ assigned' = [assigned EXCEPT ![r] = last + 1]
            /\ flight' = [flight EXCEPT ![last + 1] = "running"]
       ELSE /\ assigned' = [assigned EXCEPT ![r] = current]
            /\ UNCHANGED <<current, last, flight>>

Cancel(r) ==
    /\ state[r] \in {"ready", "waiting"}
    /\ state' = [state EXCEPT ![r] = "cancelled"]
    /\ IF current /= 0 /\ assigned[r] = current /\ Waiters(current) = {r}
       THEN /\ current' = 0
            /\ flight' = [flight EXCEPT ![current] = "cancelling"]
       ELSE /\ UNCHANGED <<current, flight>>
    /\ UNCHANGED <<last, assigned>>

\* A late outcome is delivered to the flight's own waiters. Only the
\* matching generation can clear the current entry in readFlightGroup.
Finish(id, result) ==
    /\ flight[id] \in {"running", "cancelling"}
    /\ flight' = [flight EXCEPT ![id] = IF @ = "running" THEN result ELSE "discarded"]
    /\ current' = IF current = id THEN 0 ELSE current
    /\ UNCHANGED <<last, state, assigned>>

TakeResult(r, result) ==
    /\ state[r] = "waiting"
    /\ assigned[r] \in Generations
    /\ flight[assigned[r]] = result
    /\ state' = [state EXCEPT ![r] = result]
    /\ UNCHANGED <<current, last, assigned, flight>>

Next ==
    \/ \E r \in Readers : Read(r) \/ Cancel(r) \/ TakeResult(r, "success") \/ TakeResult(r, "failed")
    \/ \E id \in Generations : Finish(id, "success") \/ Finish(id, "failed")
    \/ /\ Quiescent
       /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ current \in IDs
    /\ last \in IDs
    /\ state \in [Readers -> ReaderStates]
    /\ assigned \in [Readers -> IDs]
    /\ flight \in [Generations -> FlightStates]

OnlyCurrentRunning == {id \in Generations : flight[id] = "running"} =
                          (IF current = 0 THEN {} ELSE {current})
NoOrphanFlight == current /= 0 => Waiters(current) /= {}
CancelKeepsOtherReaders == \A id \in Generations :
    flight[id] \in {"cancelling", "discarded"} => Waiters(id) = {}
ReaderReceivesOwnResult == \A r \in Readers :
    state[r] \in {"success", "failed"} => assigned[r] \in Generations /\ state[r] = flight[assigned[r]]
ReadersSettle == <> Quiescent

=============================================================================
