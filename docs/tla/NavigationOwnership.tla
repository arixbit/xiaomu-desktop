------------------------- MODULE NavigationOwnership -------------------------
EXTENDS Naturals, Sequences

CONSTANTS MaxJobs, LegacySiteRefresh, LegacySharedSlot, LegacyRestore
VARIABLES nav, state, active, pending, nextID, closed, draft, restored
vars == <<nav, state, active, pending, nextID, closed, draft, restored>>

Tabs == {"home", "sources", "history", "media", "smb"}
Owners == {"site", "media"}
IDs == 1..MaxJobs
States == {"absent", "loading", "ready", "failed"}
Has(path, page) == \E i \in 1..Len(path) : path[i] = page
Top == nav[Len(nav)]

Init ==
    /\ nav = <<"home">>
    /\ state = [o \in Owners |-> "absent"]
    /\ active = [o \in Owners |-> 0]
    /\ pending = {}
    /\ nextID = 1
    /\ closed = FALSE
    /\ draft = FALSE
    /\ restored = FALSE

\* Keep the resource owner when an overlay is pushed, and retire it when its
\* page leaves the stack. Completed work may still be queued for dispatch.
NavTo(path) ==
    /\ nav' = path
    /\ active' = [o \in Owners |-> IF Has(path, o) THEN active[o] ELSE 0]
    /\ state' = [o \in Owners |-> IF Has(path, o) THEN state[o] ELSE "absent"]

Start(o, path) ==
    /\ nextID \in IDs
    /\ nav' = path
    /\ active' = [p \in Owners |->
        IF p = o THEN nextID ELSE IF Has(path, p) THEN active[p] ELSE 0]
    /\ state' = [p \in Owners |->
        IF p = o THEN "loading" ELSE IF Has(path, p) THEN state[p] ELSE "absent"]
    /\ pending' = pending \cup {<<o, nextID>>}
    /\ nextID' = nextID + 1
    /\ UNCHANGED <<closed, draft, restored>>

OpenSite == /\ Top = "sources" /\ Start("site", Append(nav, "site"))
OpenMedia == Start("media", <<"media">>)
ReadPage ==
    /\ Top \in Owners
    /\ state[Top] # "absent"
    /\ Start(Top, nav)

Finish(job, outcome) ==
    LET owner == job[1] IN
    /\ job \in pending
    /\ pending' = pending \ {job}
    /\ IF ~closed /\ active[owner] = job[2]
          THEN /\ active' = [active EXCEPT ![owner] = 0]
               /\ state' = [state EXCEPT ![owner] = outcome]
          ELSE UNCHANGED <<state, active>>
    /\ UNCHANGED <<nav, nextID, closed, draft, restored>>

SwitchTab(t) ==
    /\ NavTo(<<t>>)
    /\ UNCHANGED <<pending, nextID, closed, draft, restored>>

PushOverlay(page) ==
    /\ Len(nav) < 3
    /\ ~Has(nav, page)
    /\ NavTo(Append(nav, page))
    /\ UNCHANGED <<pending, nextID, closed, draft, restored>>

Pop ==
    /\ Len(nav) > 1
    /\ NavTo(SubSeq(nav, 1, Len(nav) - 1))
    /\ UNCHANGED <<pending, nextID, closed, draft, restored>>

Cancel ==
    /\ active' = [o \in Owners |-> 0]
    /\ state' = [o \in Owners |-> IF active[o] = 0 THEN state[o] ELSE "failed"]
    /\ UNCHANGED <<nav, pending, nextID, closed, draft, restored>>

OpenImport ==
    /\ ~draft
    /\ draft' = TRUE
    /\ UNCHANGED <<nav, state, active, pending, nextID, closed, restored>>

\* User-confirmed import replaces navigation and dismisses its own dialog.
ReplaceEffects ==
    /\ NavTo(<<"home">>)
    /\ draft' = FALSE
    /\ UNCHANGED <<pending, nextID, closed>>

ReplaceConfig == ReplaceEffects /\ UNCHANGED restored

\* Refresh must preserve owners even when their page is beneath an overlay.
RefreshEffects ==
    /\ state' = IF LegacySiteRefresh /\ Top # "site"
                    THEN [state EXCEPT !["site"] = "absent"] ELSE state
    /\ active' = [o \in Owners |->
          IF Top # "site" /\ ((o = "site" /\ LegacySiteRefresh) \/
                              (o = "media" /\ LegacySharedSlot))
              THEN 0 ELSE active[o]]
    /\ UNCHANGED <<nav, pending, nextID, closed, draft>>

RefreshConfig == RefreshEffects /\ UNCHANGED restored

\* This toggle makes a restore step distinguishable from a confirmed import
\* even when the old code gave both actions identical navigation effects.
RestoreConfig ==
    /\ IF LegacyRestore /\ ~Has(nav, "search") THEN ReplaceEffects ELSE RefreshEffects
    /\ restored' = ~restored

Quit ==
    /\ NavTo(<<"home">>)
    /\ closed' = TRUE
    /\ draft' = FALSE
    /\ UNCHANGED <<pending, nextID, restored>>

Next ==
    \/ \E job \in pending, outcome \in {"ready", "failed"} : Finish(job, outcome)
    \/ /\ ~closed
       /\ \/ OpenSite
          \/ OpenMedia
          \/ ReadPage
          \/ \E t \in Tabs \ {"media"} : SwitchTab(t)
          \/ \E page \in {"search", "detail"} : PushOverlay(page)
          \/ Pop
          \/ Cancel
          \/ OpenImport
          \/ ReplaceConfig
          \/ RefreshConfig
          \/ RestoreConfig
          \/ Quit
    \/ /\ closed /\ pending = {} /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ nav \in Seq(Tabs \cup {"site", "search", "detail"})
    /\ Len(nav) \in 1..3
    /\ state \in [Owners -> States]
    /\ active \in [Owners -> (IDs \cup {0})]
    /\ pending \subseteq (Owners \X IDs)
    /\ nextID \in 1..(MaxJobs + 1)
    /\ closed \in BOOLEAN
    /\ draft \in BOOLEAN
    /\ restored \in BOOLEAN

PageHasOwner == \A o \in Owners : Has(nav, o) <=> state[o] # "absent"
LoadingHasRequest ==
    \A o \in Owners : (state[o] = "loading") =>
        /\ active[o] # 0
        /\ <<o, active[o]>> \in pending
RestorePreservesNavigation == [][RestoreConfig => UNCHANGED <<nav, draft>>]_vars
=============================================================================
