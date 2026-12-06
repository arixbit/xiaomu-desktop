------------------------- MODULE PlaybackCompletion -------------------------
EXTENDS Naturals

CONSTANT SuppressAfterSleep

VARIABLES episode, observation, controls, ready, playing, buffering, settled,
          pending, failed, suppressed, slept, requestedAfterSleep

vars == <<episode, observation, controls, ready, playing, buffering, settled,
          pending, failed, suppressed, slept, requestedAfterSleep>>

Observations == {"ordinary", "nearEnd", "skipEnding", "ended"}
ControlState == [auto : BOOLEAN, loop : BOOLEAN, sleepAfter : BOOLEAN]

Init ==
    /\ episode = 1
    /\ observation = "ordinary"
    /\ controls = [auto |-> TRUE, loop |-> FALSE, sleepAfter |-> FALSE]
    /\ ready = TRUE
    /\ playing = TRUE
    /\ buffering = FALSE
    /\ settled = 0
    /\ pending = FALSE
    /\ failed = FALSE
    /\ suppressed = FALSE
    /\ slept = FALSE
    /\ requestedAfterSleep = FALSE

ChangeControls(c) ==
    /\ controls' = c
    /\ UNCHANGED <<episode, observation, ready, playing, buffering, settled,
                   pending, failed, suppressed, slept, requestedAfterSleep>>

ObserveBackend(event, isReady, isPlaying, isBuffering) ==
    /\ observation' = event
    /\ ready' = isReady
    /\ playing' = isPlaying
    /\ buffering' = isBuffering
    /\ IF event = "nearEnd" /\ event = observation /\ isReady /\ isPlaying /\ ~isBuffering
       THEN settled' = IF settled < 2 THEN settled + 1 ELSE settled
       ELSE settled' = 0
    /\ UNCHANGED <<episode, controls, pending, failed, suppressed, slept, requestedAfterSleep>>

Finished == observation = "ended" \/ observation = "skipEnding" \/ settled = 2

(* The same Ended observation can be processed on multiple UI frames. *)
FinishSleep ==
    /\ ~controls.loop /\ controls.sleepAfter /\ Finished
    /\ controls' = [controls EXCEPT !.sleepAfter = FALSE]
    /\ playing' = FALSE
    /\ settled' = 0
    /\ slept' = TRUE
    /\ suppressed' = (suppressed \/ SuppressAfterSleep)
    /\ UNCHANGED <<episode, observation, ready, buffering, pending, failed, requestedAfterSleep>>

RequestNext ==
    /\ episode = 1 /\ Finished /\ controls.auto /\ ~controls.loop /\ ~controls.sleepAfter
    /\ ~pending /\ ~failed /\ ~suppressed
    /\ pending' = TRUE
    /\ settled' = 0
    /\ requestedAfterSleep' = (requestedAfterSleep \/ slept)
    /\ UNCHANGED <<episode, observation, controls, ready, playing, buffering, failed, suppressed, slept>>

SkipAutomatic ==
    /\ suppressed' = TRUE
    /\ UNCHANGED <<episode, observation, controls, ready, playing, buffering,
                   settled, pending, failed, slept, requestedAfterSleep>>

NextFailed ==
    /\ pending
    /\ pending' = FALSE
    /\ failed' = TRUE
    /\ UNCHANGED <<episode, observation, controls, ready, playing, buffering, settled,
                   suppressed, slept, requestedAfterSleep>>

AdoptNext ==
    /\ episode = 1
    /\ episode' = 2
    /\ observation' = "ordinary"
    /\ controls' = [controls EXCEPT !.loop = FALSE]
    /\ ready' = FALSE
    /\ playing' = TRUE
    /\ buffering' = FALSE
    /\ settled' = 0
    /\ pending' = FALSE
    /\ failed' = FALSE
    /\ suppressed' = FALSE
    /\ slept' = FALSE
    /\ UNCHANGED requestedAfterSleep

Next ==
    \/ \E c \in ControlState : ChangeControls(c)
    \/ \E event \in Observations, r \in BOOLEAN, p \in BOOLEAN, b \in BOOLEAN : ObserveBackend(event, r, p, b)
    \/ FinishSleep \/ RequestNext \/ SkipAutomatic \/ NextFailed \/ AdoptNext

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ episode \in 1..2
    /\ observation \in Observations
    /\ controls \in ControlState
    /\ settled \in 0..2
    /\ <<ready, playing, buffering, pending, failed, suppressed, slept, requestedAfterSleep>> \in [1..8 -> BOOLEAN]

SleepStopsAutomaticNext == ~requestedAfterSleep
=============================================================================
