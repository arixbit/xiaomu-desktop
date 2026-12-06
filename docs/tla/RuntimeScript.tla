---------------------------- MODULE RuntimeScript ----------------------------
EXTENDS FiniteSets, Naturals

CONSTANTS Calls, VMs, SlotLimit
VARIABLES phase, vmFor, cancelled, closeRequested, closed

vars == <<phase, vmFor, cancelled, closeRequested, closed>>
Stages == {"waiting", "gate", "evaluating", "joining-observer", "done"}
GateUsers(v) == {c \in Calls : vmFor[c] = v /\ phase[c] \in {"gate", "evaluating", "joining-observer"}}
SlotUsers == {c \in Calls : phase[c] \in {"evaluating", "joining-observer"}}
CallsDone == \A c \in Calls : phase[c] = "done"
Settled == CallsDone /\ closeRequested \subseteq closed

Init ==
    /\ phase = [c \in Calls |-> "waiting"]
    /\ vmFor \in [Calls -> VMs]
    /\ cancelled = {}
    /\ closeRequested = {}
    /\ closed = {}

TakeGate(c) ==
    /\ phase[c] = "waiting"
    /\ c \notin cancelled
    /\ vmFor[c] \notin closed
    /\ GateUsers(vmFor[c]) = {}
    /\ phase' = [phase EXCEPT ![c] = "gate"]
    /\ UNCHANGED <<vmFor, cancelled, closeRequested, closed>>

TakeScriptSlot(c) ==
    /\ phase[c] = "gate"
    /\ c \notin cancelled
    /\ Cardinality(SlotUsers) < SlotLimit
    /\ phase' = [phase EXCEPT ![c] = "evaluating"]
    /\ UNCHANGED <<vmFor, cancelled, closeRequested, closed>>

CancelCall(c) ==
    /\ phase[c] /= "done"
    /\ c \notin cancelled
    /\ cancelled' = cancelled \cup {c}
    /\ UNCHANGED <<phase, vmFor, closeRequested, closed>>

RejectBeforeEval(c) ==
    /\ phase[c] \in {"waiting", "gate"}
    /\ c \in cancelled \/ vmFor[c] \in closed
    /\ phase' = [phase EXCEPT ![c] = "done"]
    /\ UNCHANGED <<vmFor, cancelled, closeRequested, closed>>

\* Cleanup requires the QuickJS entry to unwind and the interrupt observer
\* to acknowledge stop before either lease becomes available again.
FinishEval(c) ==
    /\ phase[c] = "evaluating"
    /\ phase' = [phase EXCEPT ![c] = "joining-observer"]
    /\ UNCHANGED <<vmFor, cancelled, closeRequested, closed>>

JoinObserver(c) ==
    /\ phase[c] = "joining-observer"
    /\ phase' = [phase EXCEPT ![c] = "done"]
    /\ UNCHANGED <<vmFor, cancelled, closeRequested, closed>>

RequestClose(v) ==
    /\ v \notin closeRequested
    /\ closeRequested' = closeRequested \cup {v}
    /\ UNCHANGED <<phase, vmFor, cancelled, closed>>

FreeVM(v) ==
    /\ v \in closeRequested \ closed
    /\ GateUsers(v) = {}
    /\ closed' = closed \cup {v}
    /\ UNCHANGED <<phase, vmFor, cancelled, closeRequested>>

Next ==
    \/ \E c \in Calls : TakeGate(c) \/ TakeScriptSlot(c) \/ CancelCall(c) \/
                          RejectBeforeEval(c) \/ FinishEval(c) \/ JoinObserver(c)
    \/ \E v \in VMs : RequestClose(v) \/ FreeVM(v)
    \/ /\ Settled
       /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ phase \in [Calls -> Stages]
    /\ vmFor \in [Calls -> VMs]
    /\ cancelled \subseteq Calls
    /\ closeRequested \subseteq VMs
    /\ closed \subseteq closeRequested

ExclusiveVM == \A v \in VMs : Cardinality(GateUsers(v)) <= 1
BoundedScripts == Cardinality(SlotUsers) <= SlotLimit
ClosedVMHasNoUsers == \A v \in closed : GateUsers(v) = {}
CallsSettle == <> CallsDone
RequestedClosesFinish == \A v \in VMs : (v \in closeRequested) ~> (v \in closed)

=============================================================================
