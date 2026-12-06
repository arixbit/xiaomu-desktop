------------------------------ MODULE RuntimeSMB -----------------------------
EXTENDS FiniteSets, Naturals

CONSTANTS Dials, Files, MaxGeneration
VARIABLES current, generation, dialGeneration, mount, handles

vars == <<current, generation, dialGeneration, mount, handles>>
MountStates == {"new", "dialing", "mounted", "detached", "closed"}
MountIDs == {0} \cup Dials
HeldBy(id) == {f \in Files : handles[f] = id}
Settled == current = 0 /\ \A id \in Dials : mount[id] = "closed"

Init ==
    /\ current = 0
    /\ generation = 0
    /\ dialGeneration = [id \in Dials |-> 0]
    /\ mount = [id \in Dials |-> "new"]
    /\ handles = [f \in Files |-> 0]

BeginDial(id) ==
    /\ current = 0
    /\ mount[id] = "new"
    /\ dialGeneration' = [dialGeneration EXCEPT ![id] = generation]
    /\ mount' = [mount EXCEPT ![id] = "dialing"]
    /\ UNCHANGED <<current, generation, handles>>

FinishDial(id, success) ==
    /\ mount[id] = "dialing"
    /\ IF success /\ generation = dialGeneration[id] /\ current = 0
       THEN /\ current' = id
            /\ mount' = [mount EXCEPT ![id] = "mounted"]
       ELSE /\ UNCHANGED current
            /\ mount' = [mount EXCEPT ![id] = "closed"]
    /\ UNCHANGED <<generation, dialGeneration, handles>>

Detach ==
    /\ generation < MaxGeneration
    /\ generation' = generation + 1
    /\ current' = 0
    /\ mount' = IF current = 0 THEN mount ELSE
           [mount EXCEPT ![current] = IF HeldBy(current) = {} THEN "closed" ELSE "detached"]

CloseClient ==
    /\ current /= 0 \/ \E id \in Dials : mount[id] = "dialing" /\ dialGeneration[id] = generation
    /\ Detach
    /\ UNCHANGED <<dialGeneration, handles>>

OpenFile(f) ==
    /\ current /= 0
    /\ handles[f] = 0
    /\ handles' = [handles EXCEPT ![f] = current]
    /\ UNCHANGED <<current, generation, dialGeneration, mount>>

FileDisconnected(f) ==
    /\ current /= 0
    /\ handles[f] = current
    /\ Detach
    /\ UNCHANGED <<dialGeneration, handles>>

CloseFile(f) ==
    LET id == handles[f] IN
    /\ id /= 0
    /\ handles' = [handles EXCEPT ![f] = 0]
    /\ mount' = IF mount[id] = "detached" /\ HeldBy(id) = {f}
                   THEN [mount EXCEPT ![id] = "closed"] ELSE mount
    /\ UNCHANGED <<current, generation, dialGeneration>>

Next ==
    \/ \E id \in Dials : BeginDial(id) \/ FinishDial(id, TRUE) \/ FinishDial(id, FALSE)
    \/ \E f \in Files : OpenFile(f) \/ FileDisconnected(f) \/ CloseFile(f)
    \/ CloseClient
    \/ /\ Settled
       /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ current \in MountIDs
    /\ generation \in 0..MaxGeneration
    /\ dialGeneration \in [Dials -> 0..MaxGeneration]
    /\ mount \in [Dials -> MountStates]
    /\ handles \in [Files -> MountIDs]

OnlyCurrentMounted == {id \in Dials : mount[id] = "mounted"} =
                          (IF current = 0 THEN {} ELSE {current})
NoStaleInstall == current /= 0 => dialGeneration[current] = generation
FilesRetainMount == \A f \in Files : handles[f] /= 0 =>
                                         mount[handles[f]] \in {"mounted", "detached"}
DetachedMountHasHandles == \A id \in Dials : mount[id] = "detached" => HeldBy(id) /= {}

=============================================================================
