----------------------------- MODULE ProxyRange -----------------------------
EXTENDS Integers, Sequences

CONSTANTS Chunks, ValidateRanges
VARIABLES phase, received, output

vars == <<phase, received, output>>
Offsets == 1..Chunks
Replies == {"exact", "whole", "wrong-offset", "changed-total",
            "short-body", "long-body"}
Terminal == {"direct", "done", "aborted"}

Init ==
    /\ phase = "probe"
    /\ received = [i \in Offsets |-> "waiting"]
    /\ output = <<>>

\* The first response establishes total size before the headers are written.
\* "exact" combines HTTP 206, matching Content-Range and exact body length.
Probe(reply) ==
    /\ phase = "probe"
    /\ IF reply = "exact" \/
          (~ValidateRanges /\ reply \in {"wrong-offset", "short-body", "long-body"})
       THEN /\ phase' = IF Chunks = 1 THEN "done" ELSE "stream"
            /\ received' = [received EXCEPT ![1] = reply]
            /\ output' = <<reply>>
       ELSE /\ phase' = "direct"
            /\ UNCHANGED <<received, output>>

Receive(i, reply) ==
    /\ phase = "stream"
    /\ i \in 2..Chunks
    /\ received[i] = "waiting"
    /\ reply \in Replies
    /\ received' = [received EXCEPT ![i] = reply]
    /\ phase' = IF ValidateRanges /\ reply /= "exact" THEN "aborted" ELSE phase
    /\ UNCHANGED output

WriteNext ==
    LET i == Len(output) + 1 IN
    /\ phase = "stream"
    /\ i \in Offsets
    /\ received[i] \in Replies
    /\ phase' = IF i = Chunks THEN "done" ELSE phase
    /\ output' = Append(output, received[i])
    /\ UNCHANGED received

Cancel ==
    /\ phase \in {"probe", "stream"}
    /\ phase' = "aborted"
    /\ UNCHANGED <<received, output>>

Next ==
    \/ \E reply \in Replies : Probe(reply)
    \/ \E i \in Offsets, reply \in Replies : Receive(i, reply)
    \/ WriteNext
    \/ Cancel
    \/ /\ phase \in Terminal
       /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK ==
    /\ phase \in {"probe", "stream"} \cup Terminal
    /\ received \in [Offsets -> Replies \cup {"waiting"}]
    /\ output \in Seq(Replies)
    /\ Len(output) <= Chunks

VerifiedPrefix == \A i \in 1..Len(output) : output[i] = "exact" /\ output[i] = received[i]
FallbackBeforeCommit == phase = "direct" => Len(output) = 0
CompleteLength == phase = "done" => Len(output) = Chunks
RequestEnds == <> (phase \in Terminal)

=============================================================================
