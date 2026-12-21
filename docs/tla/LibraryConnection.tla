-------------------------- MODULE LibraryConnection --------------------------
EXTENDS Naturals

CONSTANTS MaxAttempts, LegacyDismiss, LegacyWrite
VARIABLES dialog, nextID, active, pending, memory, disk, error, badCommit, closed
vars == <<dialog, nextID, active, pending, memory, disk, error, badCommit, closed>>

Protocols == {"media", "smb"}
Accounts == {"original", "replacement", "none"}
IDs == 1..MaxAttempts

Init ==
    /\ dialog = "closed"
    /\ nextID = 1
    /\ active = 0
    /\ pending = {}
    /\ memory = [p \in Protocols |-> "original"]
    /\ disk = memory
    /\ error = FALSE
    /\ badCommit = FALSE
    /\ closed = FALSE

Open(p) ==
    /\ dialog' = p
    /\ active' = IF LegacyDismiss THEN active ELSE 0
    /\ error' = FALSE
    /\ UNCHANGED <<nextID, pending, memory, disk, badCommit, closed>>

Submit ==
    /\ dialog \in Protocols
    /\ active = 0
    /\ nextID \in IDs
    /\ pending' = pending \cup {<<dialog, nextID>>}
    /\ active' = nextID
    /\ nextID' = nextID + 1
    /\ error' = FALSE
    /\ UNCHANGED <<dialog, memory, disk, badCommit, closed>>

Dismiss ==
    /\ dialog \in Protocols
    /\ dialog' = "closed"
    /\ active' = IF LegacyDismiss THEN active ELSE 0
    /\ error' = FALSE
    /\ UNCHANGED <<nextID, pending, memory, disk, badCommit, closed>>

Persist(protocol, value, written) ==
    /\ disk' = IF written THEN [disk EXCEPT ![protocol] = value] ELSE disk
    /\ memory' =
        IF written \/ (LegacyWrite /\ protocol = "media")
        THEN [memory EXCEPT ![protocol] = value]
        ELSE memory

Finish(job, outcome) ==
    LET protocol == job[1] IN
    /\ job \in pending
    /\ pending' = pending \ {job}
    /\ IF ~closed /\ active = job[2] /\ (dialog = protocol \/ LegacyDismiss)
       THEN
           /\ active' = 0
           /\ IF outcome = "connectionFailure"
              THEN /\ error' = TRUE
                   /\ UNCHANGED <<memory, disk, dialog, badCommit>>
              ELSE
                  /\ Persist(protocol, "replacement", outcome = "saved")
                  /\ dialog' = IF outcome = "saved" \/ (LegacyWrite /\ protocol = "media") THEN "closed" ELSE dialog
                  /\ error' = (dialog' # "closed")
                  /\ badCommit' = (badCommit \/ (dialog # protocol /\ outcome = "saved"))
       ELSE
           UNCHANGED <<active, memory, disk, dialog, error, badCommit>>
    /\ UNCHANGED <<nextID, closed>>

Remove(p, written) ==
    /\ dialog = "closed"
    /\ memory[p] # "none"
    /\ Persist(p, "none", written)
    /\ UNCHANGED <<dialog, nextID, active, pending, error, badCommit, closed>>

Quit ==
    /\ closed' = TRUE
    /\ dialog' = "closed"
    /\ active' = 0
    /\ error' = FALSE
    /\ UNCHANGED <<nextID, pending, memory, disk, badCommit>>

Next ==
    \/ \E job \in pending, outcome \in {"saved", "connectionFailure", "writeFailure"} : Finish(job, outcome)
    \/ /\ ~closed
       /\ \/ \E p \in Protocols : Open(p)
          \/ Submit
          \/ Dismiss
          \/ \E p \in Protocols, written \in BOOLEAN : Remove(p, written)
          \/ Quit
    \/ /\ closed /\ pending = {} /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ dialog \in Protocols \cup {"closed"}
    /\ nextID \in 1..(MaxAttempts + 1)
    /\ active \in IDs \cup {0}
    /\ pending \subseteq (Protocols \X IDs)
    /\ memory \in [Protocols -> Accounts]
    /\ disk \in [Protocols -> Accounts]
    /\ error \in BOOLEAN
    /\ badCommit \in BOOLEAN
    /\ closed \in BOOLEAN

DialogOwnsRequest ==
    active # 0 => <<dialog, active>> \in pending
CanceledCannotCommit == ~badCommit
MemoryMatchesDisk == memory = disk
=============================================================================
