---------------------------- MODULE UpdateManifest ----------------------------
EXTENDS Naturals

CONSTANTS Retries, Repaired
VARIABLES manifest, stage, attempt, lastReply, outcome
vars == <<manifest, stage, attempt, lastReply, outcome>>

Replies == {"Success", "Missing", "Transient", "Rejected"}
Init ==
    /\ manifest = "Primary"
    /\ stage = "Request"
    /\ attempt = 0
    /\ lastReply = "None"
    /\ outcome = "None"

Receive(reply) ==
    /\ stage = "Request"
    /\ lastReply' = reply
    /\ IF reply = "Missing" /\ manifest = "Primary"
       THEN /\ manifest' = "Universal"
            /\ attempt' = 0
            /\ stage' = "Request"
            /\ outcome' = "None"
       ELSE /\ UNCHANGED <<manifest, attempt>>
            /\ IF reply = "Transient" /\ attempt < Retries
               THEN /\ stage' = "Backoff"
                    /\ outcome' = "None"
               ELSE /\ stage' = "Done"
                    /\ outcome' = IF Repaired \/ manifest = "Primary" \/ reply = "Success"
                                   THEN reply ELSE "Missing"

Retry ==
    /\ stage = "Backoff"
    /\ stage' = "Request"
    /\ attempt' = attempt + 1
    /\ UNCHANGED <<manifest, lastReply, outcome>>

Cancel ==
    /\ stage \in {"Request", "Backoff"}
    /\ stage' = "Done"
    /\ lastReply' = "Canceled"
    /\ outcome' = IF Repaired \/ manifest = "Primary" THEN "Canceled" ELSE "Missing"
    /\ UNCHANGED <<manifest, attempt>>

Next == (\E response \in Replies : Receive(response)) \/ Retry \/ Cancel
Spec == Init /\ [][Next]_vars /\ WF_vars(Retry \/ Cancel) /\
        WF_vars((\E response \in Replies : Receive(response)) \/ Cancel)

TypeOK ==
    /\ manifest \in {"Primary", "Universal"}
    /\ stage \in {"Request", "Backoff", "Done"}
    /\ attempt \in 0..Retries
    /\ lastReply \in Replies \cup {"None", "Canceled"}
    /\ outcome \in Replies \cup {"None", "Canceled"}

RetryBound == stage = "Backoff" => attempt < Retries
LatestOutcome == stage = "Done" => outcome = lastReply
Terminates == <> (stage = "Done")
=============================================================================
