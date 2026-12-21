-------------------------- MODULE SearchLifecycle ---------------------------
EXTENDS Naturals

CONSTANT MaxPasses
VARIABLES query, active, pending, visible, failed, stopped, nextID, closed
vars == <<query, active, pending, visible, failed, stopped, nextID, closed>>

Queries == {"first", "second"}
Domains == {"site", "private"}
IDs == 1..MaxPasses
Jobs == Domains \X Queries \X IDs
None == [d \in Domains |-> 0]

Init ==
    /\ query = "none"
    /\ active = None
    /\ pending = {}
    /\ visible = {}
    /\ failed = {}
    /\ stopped = FALSE
    /\ nextID = 1
    /\ closed = FALSE

Start(q, domains) ==
    /\ nextID \in IDs
    /\ query' = q
    /\ active' = [d \in Domains |-> IF d \in domains THEN nextID ELSE 0]
    /\ pending' = pending \cup {<<d, q, nextID>> : d \in domains}
    /\ nextID' = nextID + 1
    /\ stopped' = FALSE
    /\ UNCHANGED closed

Fresh(q) ==
    /\ Start(q, Domains)
    /\ visible' = {}
    /\ failed' = {}

Retry ==
    /\ query \in Queries
    /\ active = None
    /\ (stopped \/ failed # {})
    /\ Start(query, IF stopped THEN Domains ELSE failed)
    /\ visible' = visible
    /\ failed' = {}

Stop ==
    /\ query \in Queries
    /\ active' = None
    /\ stopped' = TRUE
    /\ UNCHANGED <<query, pending, visible, failed, nextID, closed>>

\* A different configuration invalidates the site scan but not the private
\* one. Stopped site results survive only while their site still exists.
Refresh(keepSite) ==
    /\ query \in Queries
    /\ IF stopped
       THEN /\ UNCHANGED <<active, pending, failed, nextID>>
            /\ visible' = {hit \in visible : hit[1] # "site" \/ keepSite}
       ELSE /\ nextID \in IDs
            /\ active' = [active EXCEPT !["site"] = nextID]
            /\ pending' = pending \cup {<<"site", query, nextID>>}
            /\ visible' = {hit \in visible : hit[1] # "site"}
            /\ failed' = failed \ {"site"}
            /\ nextID' = nextID + 1
    /\ UNCHANGED <<query, stopped, closed>>

Current(job) ==
    /\ ~closed
    /\ job[3] = active[job[1]]
    /\ job[2] = query

Publish(job) ==
    /\ job \in pending
    /\ Current(job)
    /\ visible' = visible \cup {<<job[1], job[2]>>}
    /\ UNCHANGED <<query, active, pending, failed, stopped, nextID, closed>>

Finish(job, success) ==
    /\ job \in pending
    /\ pending' = pending \ {job}
    /\ IF Current(job)
          THEN /\ active' = [active EXCEPT ![job[1]] = 0]
               /\ failed' = IF success THEN failed ELSE failed \cup {job[1]}
          ELSE UNCHANGED <<active, failed>>
    /\ UNCHANGED <<query, visible, stopped, nextID, closed>>

ExitSearch ==
    /\ query' = "none"
    /\ active' = None
    /\ visible' = {}
    /\ failed' = {}
    /\ stopped' = FALSE
    /\ UNCHANGED <<pending, nextID>>

Leave == ExitSearch /\ UNCHANGED closed
Quit == ExitSearch /\ (closed' = TRUE)

Next ==
    \/ \E job \in pending, success \in BOOLEAN : Finish(job, success)
    \/ /\ ~closed
       /\ \/ \E q \in Queries : Fresh(q)
          \/ Retry
          \/ Stop
          \/ \E keepSite \in BOOLEAN : Refresh(keepSite)
          \/ \E job \in pending : Publish(job)
          \/ Leave
          \/ Quit
    \/ /\ closed /\ pending = {} /\ UNCHANGED vars

FairCompletion == \A job \in Jobs : WF_vars(\E success \in BOOLEAN : Finish(job, success))
Spec == Init /\ [][Next]_vars /\ FairCompletion

TypeOK ==
    /\ query \in Queries \cup {"none"}
    /\ active \in [Domains -> (IDs \cup {0})]
    /\ pending \subseteq Jobs
    /\ visible \subseteq (Domains \X Queries)
    /\ failed \subseteq Domains
    /\ stopped \in BOOLEAN
    /\ nextID \in 1..(MaxPasses + 1)
    /\ closed \in BOOLEAN

ResultsMatchQuery == \A hit \in visible : hit[2] = query
NoWorkWhenStopped == (stopped \/ query = "none" \/ closed) => active = None
ActiveHasWork ==
    \A d \in Domains : active[d] # 0 => <<d, query, active[d]>> \in pending
EachPassSettles == \A job \in Jobs : (job \in pending) ~> (job \notin pending)
=============================================================================
