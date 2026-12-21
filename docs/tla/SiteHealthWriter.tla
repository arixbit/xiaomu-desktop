-------------------------- MODULE SiteHealthWriter --------------------------
EXTENDS Naturals

CONSTANTS MaxVersion, Repaired
VARIABLES desired, saved, dirty, wake, writing, finalWrite, phase, diskOK, writeFailed
vars == <<desired, saved, dirty, wake, writing, finalWrite, phase, diskOK, writeFailed>>

Init ==
    /\ desired = 0
    /\ saved = 0
    /\ dirty = FALSE
    /\ wake = FALSE
    /\ writing = 0
    /\ finalWrite = FALSE
    /\ phase = "Open"
    /\ diskOK = TRUE
    /\ writeFailed = FALSE

Schedule ==
    /\ phase = "Open"
    /\ desired < MaxVersion
    /\ desired' = desired + 1
    /\ dirty' = TRUE
    /\ wake' = TRUE
    /\ UNCHANGED <<saved, writing, finalWrite, phase, diskOK, writeFailed>>

BeginWrite ==
    /\ phase # "Closed"
    /\ writing = 0
    /\ dirty
    /\ (phase = "Closing" \/ wake)
    /\ writing' = desired
    /\ finalWrite' = (phase = "Closing")
    /\ dirty' = FALSE
    /\ wake' = FALSE
    /\ UNCHANGED <<desired, saved, phase, diskOK, writeFailed>>

FinishWrite ==
    /\ writing # 0
    /\ saved' = IF diskOK THEN writing ELSE saved
    /\ writeFailed' = ~diskOK
    /\ dirty' = (dirty \/ (~diskOK /\ Repaired))
    /\ phase' = IF finalWrite THEN "Closed" ELSE phase
    /\ writing' = 0
    /\ finalWrite' = FALSE
    /\ UNCHANGED <<desired, wake, diskOK>>

ChangeFilesystem ==
    /\ phase # "Closed"
    /\ diskOK' = ~diskOK
    /\ UNCHANGED <<desired, saved, dirty, wake, writing, finalWrite, phase, writeFailed>>

Close ==
    /\ phase = "Open"
    /\ phase' = "Closing"
    /\ UNCHANGED <<desired, saved, dirty, wake, writing, finalWrite, diskOK, writeFailed>>

FinishCloseWithoutWrite ==
    /\ phase = "Closing"
    /\ writing = 0
    /\ ~dirty
    /\ phase' = "Closed"
    /\ UNCHANGED <<desired, saved, dirty, wake, writing, finalWrite, diskOK, writeFailed>>

Worker == BeginWrite \/ FinishWrite \/ FinishCloseWithoutWrite
Next == Schedule \/ Worker \/ ChangeFilesystem \/ Close
Spec == Init /\ [][Next]_vars /\ WF_vars(Worker)

TypeOK ==
    /\ desired \in 0..MaxVersion
    /\ saved \in 0..desired
    /\ writing \in 0..desired
    /\ phase \in {"Open", "Closing", "Closed"}
    /\ dirty \in BOOLEAN
    /\ wake \in BOOLEAN
    /\ finalWrite \in BOOLEAN
    /\ diskOK \in BOOLEAN
    /\ writeFailed \in BOOLEAN

LatestSnapshotRetained ==
    (phase # "Closed" /\ desired # saved /\ writing # desired) => dirty

CleanCloseSavesLatest == (phase = "Closed" /\ ~writeFailed) => saved = desired
CloseTerminates == (phase = "Closing") ~> (phase = "Closed")
=============================================================================
