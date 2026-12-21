------------------------------ MODULE JobSlot ------------------------------
EXTENDS Naturals

CONSTANT MaxJobs
Ids == 1..MaxJobs
NoJob == 0

VARIABLES started, owner, closed, stage, expired, queuedWithResource,
          published, discarded, invalidEffect
vars == <<started, owner, closed, stage, expired, queuedWithResource,
          published, discarded, invalidEffect>>

Init ==
    /\ started = 0
    /\ owner = NoJob
    /\ closed = FALSE
    /\ stage = [id \in Ids |-> "Unused"]
    /\ expired = {}
    /\ queuedWithResource = {}
    /\ published = {}
    /\ discarded = {}
    /\ invalidEffect = FALSE

Start ==
    /\ ~closed
    /\ started < MaxJobs
    /\ started' = started + 1
    /\ owner' = started'
    /\ stage' = [stage EXCEPT ![started'] = "Working"]
    /\ UNCHANGED <<closed, expired, queuedWithResource, published, discarded, invalidEffect>>

Cancel ==
    /\ owner # NoJob
    /\ owner' = NoJob
    /\ UNCHANGED <<started, closed, stage, expired, queuedWithResource, published, discarded, invalidEffect>>

Expire(id) ==
    /\ stage[id] \in {"Working", "Success", "Error"}
    /\ id \notin expired
    /\ expired' = expired \cup {id}
    /\ UNCHANGED <<started, owner, closed, stage, queuedWithResource, published, discarded, invalidEffect>>

Return(id, outcome, resource) ==
    /\ stage[id] = "Working"
    /\ stage' = [stage EXCEPT ![id] = outcome]
    /\ queuedWithResource' = IF resource THEN queuedWithResource \cup {id} ELSE queuedWithResource
    /\ UNCHANGED <<started, owner, closed, expired, published, discarded, invalidEffect>>

Dispatch(id) ==
    LET validOwner == owner = id /\ ~closed /\ id \notin expired
        success == validOwner /\ stage[id] = "Success"
    IN /\ stage[id] \in {"Success", "Error"}
       /\ owner' = IF owner = id THEN NoJob ELSE owner
       /\ stage' = [stage EXCEPT ![id] = "Done"]
       /\ published' = IF success THEN published \cup {id} ELSE published
       /\ discarded' = IF ~success /\ id \in queuedWithResource THEN discarded \cup {id} ELSE discarded
       /\ invalidEffect' = (invalidEffect \/ (id \in (published' \ published) /\ ~validOwner))
       /\ UNCHANGED <<started, closed, expired, queuedWithResource>>

Close ==
    /\ ~closed
    /\ closed' = TRUE
    /\ owner' = NoJob
    /\ UNCHANGED <<started, stage, expired, queuedWithResource, published, discarded, invalidEffect>>

Next ==
    \/ Start \/ Cancel \/ Close
    \/ (\E id \in Ids : Expire(id) \/ Dispatch(id))
    \/ (\E id \in Ids, outcome \in {"Success", "Error"}, resource \in BOOLEAN : Return(id, outcome, resource))

Spec == Init /\ [][Next]_vars /\ (\A id \in Ids : WF_vars(Dispatch(id)))

TypeOK ==
    /\ started \in 0..MaxJobs
    /\ owner \in 0..started
    /\ closed \in BOOLEAN
    /\ stage \in [Ids -> {"Unused", "Working", "Success", "Error", "Done"}]
    /\ expired \subseteq Ids
    /\ queuedWithResource \subseteq Ids
    /\ published \subseteq Ids
    /\ discarded \subseteq Ids
    /\ invalidEffect \in BOOLEAN

OnlyCurrentPublishes == ~invalidEffect
ResultDisposedOnce ==
    /\ published \cap discarded = {}
    /\ \A id \in queuedWithResource : stage[id] = "Done" => id \in published \cup discarded
DeliverReturnedResults ==
    \A id \in Ids : (stage[id] \in {"Success", "Error"}) ~> (stage[id] = "Done")
=============================================================================
