------------------------ MODULE DiscoveryPagination --------------------------
EXTENDS Naturals

CONSTANTS MaxJobs, LegacyCache
VARIABLES visible, cached, watermark, requests, saves, nextID, active, closed
vars == <<visible, cached, watermark, requests, saves, nextID, active, closed>>

IDs == 1..MaxJobs
Operations == {"refresh", "page"}
Snapshot == (0..MaxJobs) \X (0..3)
Requests == IDs \X Operations \X Snapshot
Saves == IDs \X Snapshot
Empty == <<0, 0>>

Init ==
    /\ visible = Empty
    /\ cached = Empty
    /\ watermark = Empty
    /\ requests = {}
    /\ saves = {}
    /\ nextID = 1
    /\ active = 0
    /\ closed = FALSE

AtLeast(a, b) == a[1] > b[1] \/ (a[1] = b[1] /\ a[2] >= b[2])

Start(operation) ==
    /\ ~closed
    /\ nextID \in IDs
    /\ IF operation = "page"
          THEN /\ active = 0
               /\ visible[2] \in 1..2
          ELSE /\ ~(\E request \in requests :
                       request[1] = active /\ request[2] = "refresh")
               /\ ~(\E save \in saves : save[1] = active /\ save[2] = <<active, 1>>)
    /\ requests' = requests \cup {<<nextID, operation, visible>>}
    /\ nextID' = nextID + 1
    /\ active' = nextID
    /\ UNCHANGED <<visible, cached, watermark, saves, closed>>

\* A fetch may return before a force refresh or quit, whereas its disk write
\* and enqueued UI callback can happen later.
Fetch(job, success) ==
    /\ job \in requests
    /\ requests' = requests \ {job}
    /\ IF success
       THEN LET result == IF job[2] = "refresh"
                             THEN <<job[1], 1>>
                             ELSE <<job[3][1], job[3][2] + 1>> IN
            /\ saves' = saves \cup {<<job[1], result>>}
            /\ UNCHANGED active
       ELSE /\ UNCHANGED saves
            /\ active' = IF active = job[1] THEN 0 ELSE active
    /\ UNCHANGED <<visible, cached, watermark, nextID, closed>>

Finish(save, diskAvailable) ==
    LET result == save[2] IN
    /\ save \in saves
    /\ saves' = saves \ {save}
    /\ IF diskAvailable
       THEN /\ cached' = IF LegacyCache \/ AtLeast(result, cached) THEN result ELSE cached
            /\ watermark' = IF AtLeast(result, watermark) THEN result ELSE watermark
       ELSE UNCHANGED <<cached, watermark>>
    /\ IF ~closed /\ active = save[1]
       THEN /\ visible' = result
            /\ active' = 0
       ELSE UNCHANGED <<visible, active>>
    /\ UNCHANGED <<requests, nextID, closed>>

Quit ==
    /\ ~closed
    /\ closed' = TRUE
    /\ active' = 0
    /\ UNCHANGED <<visible, cached, watermark, requests, saves, nextID>>

Next ==
    \/ \E operation \in Operations : Start(operation)
    \/ \E job \in requests, success \in BOOLEAN : Fetch(job, success)
    \/ \E save \in saves, diskAvailable \in BOOLEAN : Finish(save, diskAvailable)
    \/ Quit
    \/ /\ closed /\ requests = {} /\ saves = {} /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ visible \in Snapshot
    /\ cached \in Snapshot
    /\ watermark \in Snapshot
    /\ requests \subseteq Requests
    /\ saves \subseteq Saves
    /\ nextID \in 1..(MaxJobs + 1)
    /\ active \in IDs \cup {0}
    /\ closed \in BOOLEAN

CacheKeepsLatest == cached = watermark
UpdatesFollowCurrentPage == [][AtLeast(visible', visible)]_vars
=============================================================================
