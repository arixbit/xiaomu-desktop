--------------------------- MODULE PlaybackIntent ---------------------------
EXTENDS Naturals

CONSTANTS MaxPlayback, MaxPlaylists, ClaimLivePlayback, GuardResume

Kinds == {"none", "episode", "direct", "live", "catchup", "resume"}
Sources == {"A", "B"}
NoResume == [owner |-> 0, playlist |-> 0, source |-> "none"]
NoPublication == [kind |-> "none", owner |-> 0, latest |-> 0,
                   source |-> "none", expectedSource |-> "none"]

VARIABLES intent, episodeOwner, episodes, listGen, lists, visibleSource,
          resume, publication

vars == <<intent, episodeOwner, episodes, listGen, lists, visibleSource,
          resume, publication>>

Init ==
    /\ intent = 0
    /\ episodeOwner = 0
    /\ episodes = {}
    /\ listGen = 0
    /\ lists = {}
    /\ visibleSource = "none"
    /\ resume = NoResume
    /\ publication = NoPublication

Publish(kind, owner, latest, source, expectedSource) ==
    publication' = [kind |-> kind, owner |-> owner, latest |-> latest,
                     source |-> source, expectedSource |-> expectedSource]

(* runUntil(jobPlay) defers completion until the UI dispatcher runs. *)
RequestEpisode ==
    /\ intent < MaxPlayback
    /\ intent' = intent + 1
    /\ episodeOwner' = intent'
    /\ episodes' = episodes \cup {intent'}
    /\ UNCHANGED <<listGen, lists, visibleSource, resume, publication>>

CompleteEpisode(ticket, success) ==
    /\ ticket \in episodes
    /\ episodes' = episodes \ {ticket}
    /\ IF ticket = episodeOwner
       THEN /\ episodeOwner' = 0
            /\ IF success
               THEN Publish("episode", ticket, intent, "none", "none")
               ELSE UNCHANGED publication
       ELSE UNCHANGED <<episodeOwner, publication>>
    /\ UNCHANGED <<intent, listGen, lists, visibleSource, resume>>

(* Explicit URL, live channel, or catch-up actions open on the UI thread. *)
OpenImmediately(kind, success) ==
    /\ intent < MaxPlayback
    /\ intent' = intent + 1
    /\ episodeOwner' = IF kind = "direct" \/ ClaimLivePlayback THEN 0 ELSE episodeOwner
    /\ IF success
       THEN Publish(kind, intent', intent', "none", "none")
       ELSE UNCHANGED publication
    /\ UNCHANGED <<episodes, listGen, lists, visibleSource, resume>>

CancelPlayback ==
    /\ intent < MaxPlayback
    /\ intent' = intent + 1
    /\ episodeOwner' = 0
    /\ UNCHANGED <<episodes, listGen, lists, visibleSource, resume, publication>>

(* A normal playlist selection only loads channels. Restore also requests playback. *)
RequestPlaylist(source, restoring) ==
    /\ listGen < MaxPlaylists
    /\ ~restoring \/ intent < MaxPlayback
    /\ listGen' = listGen + 1
    /\ lists' = lists \cup {[id |-> listGen', source |-> source]}
    /\ IF restoring
       THEN /\ intent' = intent + 1
            /\ episodeOwner' = 0
            /\ resume' = [owner |-> intent', playlist |-> listGen', source |-> source]
       ELSE UNCHANGED <<intent, episodeOwner, resume>>
    /\ UNCHANGED <<episodes, visibleSource, publication>>

CompletePlaylist(job, loaded, channelPresent) ==
    /\ job \in lists
    /\ lists' = lists \ {job}
    /\ LET usable == job.id = listGen /\ loaded
           ownsResume == resume.owner # 0 /\
               (~GuardResume \/ (job.id = resume.playlist /\ resume.owner = intent))
       IN /\ visibleSource' = IF usable THEN job.source ELSE visibleSource
          /\ IF usable /\ ownsResume
             THEN /\ resume' = NoResume
                  /\ IF channelPresent
                     THEN /\ Publish("resume", resume.owner, intent, job.source, resume.source)
                          /\ episodeOwner' = 0
                     ELSE UNCHANGED <<publication, episodeOwner>>
             ELSE UNCHANGED <<resume, publication, episodeOwner>>
    /\ UNCHANGED <<intent, episodes, listGen>>

Next ==
    \/ RequestEpisode
    \/ \E ticket \in episodes, success \in BOOLEAN : CompleteEpisode(ticket, success)
    \/ \E kind \in {"direct", "live", "catchup"}, success \in BOOLEAN : OpenImmediately(kind, success)
    \/ CancelPlayback
    \/ \E source \in Sources, restoring \in BOOLEAN : RequestPlaylist(source, restoring)
    \/ \E job \in lists, loaded \in BOOLEAN, present \in BOOLEAN : CompletePlaylist(job, loaded, present)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ intent \in 0..MaxPlayback
    /\ episodeOwner \in {0} \cup episodes
    /\ episodes \subseteq 1..intent
    /\ listGen \in 0..MaxPlaylists
    /\ lists \subseteq [id : 1..listGen, source : Sources]
    /\ visibleSource \in Sources \cup {"none"}
    /\ resume \in [owner : 0..intent, playlist : 0..listGen, source : Sources \cup {"none"}]
    /\ publication \in [kind : Kinds, owner : 0..intent, latest : 0..intent,
                        source : Sources \cup {"none"}, expectedSource : Sources \cup {"none"}]

LatestIntentPublishes == publication.owner = publication.latest
ResumeUsesRequestedPlaylist == publication.source = publication.expectedSource
=============================================================================
