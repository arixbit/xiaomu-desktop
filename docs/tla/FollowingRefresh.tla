-------------------------- MODULE FollowingRefresh --------------------------
EXTENDS Naturals

CONSTANT MaxRevision
Revisions == 0..MaxRevision
Counts == 0..2
Replies == {"Error", "Empty", "Episodes"}
EmptyEntry == [added |-> 0, checked |-> 0, count |-> 0]

VARIABLES revision, generation, active, entry, pending, effects
vars == <<revision, generation, active, entry, pending, effects>>

Init ==
    /\ revision = 0
    /\ generation = 0
    /\ active = FALSE
    /\ entry = EmptyEntry
    /\ pending = {}
    /\ effects = [stale |-> FALSE, falseNotice |-> FALSE]

Add ==
    /\ entry.added = 0
    /\ revision < MaxRevision
    /\ revision' = revision + 1
    /\ entry' = [EmptyEntry EXCEPT !.added = revision']
    /\ UNCHANGED <<generation, active, pending, effects>>

Remove ==
    /\ entry.added # 0
    /\ entry' = EmptyEntry
    /\ UNCHANGED <<revision, generation, active, pending, effects>>

DetailOpened(count) ==
    /\ entry.added # 0
    /\ revision < MaxRevision
    /\ revision' = revision + 1
    /\ entry' = [entry EXCEPT !.checked = revision', !.count = count]
    /\ UNCHANGED <<generation, active, pending, effects>>

Refresh ==
    /\ entry.added # 0
    /\ generation < MaxRevision
    /\ generation' = generation + 1
    /\ active' = TRUE
    /\ pending' = pending \cup {[gen |-> generation', added |-> entry.added,
                                  since |-> revision, oldCount |-> entry.count]}
    /\ UNCHANGED <<revision, entry, effects>>

Cancel ==
    /\ active
    /\ active' = FALSE
    /\ UNCHANGED <<revision, generation, entry, pending, effects>>

Finish(request, reply, count, saveOK) ==
    LET owner == active /\ request.gen = generation
        fresh == request.added = entry.added /\ request.since >= entry.checked
        publish == owner /\ fresh /\ reply = "Episodes" /\ saveOK /\ revision < MaxRevision
        notice == publish /\ request.oldCount > 0 /\ count > request.oldCount
    IN /\ request \in pending
       /\ pending' = pending \ {request}
       /\ active' = (active /\ ~owner)
       /\ revision' = IF publish THEN revision + 1 ELSE revision
       /\ entry' = IF publish THEN [entry EXCEPT !.checked = revision', !.count = count] ELSE entry
       /\ effects' = [stale |-> (effects.stale \/ (publish /\ (~owner \/ ~fresh))),
                       falseNotice |-> (effects.falseNotice \/
                                         (notice /\ (entry.count = 0 \/ count <= entry.count)))]
       /\ UNCHANGED generation

Next == Add \/ Remove \/ Refresh \/ Cancel
        \/ (\E count \in Counts \ {0} : DetailOpened(count))
        \/ (\E request \in pending, reply \in Replies, count \in Counts \ {0}, saveOK \in BOOLEAN :
             Finish(request, reply, count, saveOK))

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ revision \in Revisions
    /\ generation \in Revisions
    /\ active \in BOOLEAN
    /\ entry \in [added : Revisions, checked : Revisions, count : Counts]
    /\ pending \subseteq [gen : Revisions, added : Revisions, since : Revisions, oldCount : Counts]
    /\ effects \in [stale : BOOLEAN, falseNotice : BOOLEAN]

CurrentRefreshOnly == ~effects.stale
NoticeRequiresNewEpisodes == ~effects.falseNotice
=============================================================================
