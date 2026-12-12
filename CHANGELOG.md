# Changelog

## v0.14.2 (2026-12-11): a leave pushed before its links end

### Fixed
- A leave is pushed to the members before the links only the group held
  end: pushed in the background, it could arrive after its link ended,
  and be refused (v0.14.1's fix lost it that way under load).

## v0.14.1 (2026-12-11): a newcomer's leave heard

### Fixed
- A newcomer leaving a group before its profile went out (made and
  pushed in the background once the list names it) sends its profile
  with its leave: the members couldn't take the leave without it, and
  kept it a member for good.

## v0.14.0 (2026-12-11): confirmed rotations name their key, files probed as opened, ID3 sniffing

### Added
- `describe.Prober.ProbeFile` and `ReadFramesFile`: a probe of a file the
  caller opened and checked, nothing opened again by its path (a file
  swapped in at the path between the check and the probe was probed
  instead). The file is read from its start whatever its offset; `Probe`
  reads its head that way too.
- `Engine.SetMaxBitrate`: this server's own cap on what peers play here
  (`Config.MaxBitrateKbps`) changed while the engine runs; it was read
  at start only.

### Changed
- `Engine.ConfirmRotation(ctx, id, fingerprint)` takes the fingerprint
  the operator compared: a newer rotation statement could put another
  key in the pending one's place between the comparison and the
  confirmation, and that key was confirmed. Another key waiting now
  answers `ErrPendingChanged`, nothing confirmed.

### Security
- `describe.Sniff` no longer takes a file that starts with an ID3v2 tag
  for MP3 whatever follows the tag: audio frames must follow it, else
  the type is "" (ffmpeg skips such a tag before it guesses a type, so a
  concat list or a playlist behind one was read as such). A tag longer
  than the bytes sniffed is read past by `describe.AfterID3`, which
  `Prober.Probe` uses: an MP3 with a large cover picture still probes.

## v0.13.0 (2026-12-09): overflow as a proof, checkpoints, faster groups

### Changed
- A group event's signature is verified once: a bounded cache remembers
  each event that verified, by its ID and signature, so a group's list
  read again after a change checks only the new events (17.5 s to 2.3 s for 50,000 events; an owner's act with 10,000 events, 9.1 s to 1.0 s).
- A group's replay no longer grows with the square of its list: an
  event waiting for `founded`, its member's previous `seq` or its
  member's `joined` is set aside until that is replayed, instead of being
  tried again after each event. Same order, same results (89 s to 18 s for 50,000 events, 6.4 s to 4.1 s for 10,000;
  what is left is mostly checking signatures).
- A ban raises its target in a checkpoint (msfp-spec 2847f33, groups
  3.7, decision 18). A raised member's `banned` or `admin` with `on`
  false raises its target up to its `lastSeq`, its last 30 days
  included, and the target comes first in the checkpoint. Before, a
  recent ban of the owner's held its checkpoints up for 30 days.
- MSFP's proposal 20 (msfp-spec dae2221 and 5b3028d): overflow as a
  proof, and checkpoints (groups 3.2, 3.7, 8.1).
  - A member that signs more than 100 events dated in one UTC day (or
    more than 10 profiles) is out from that day on, as if banned. A
    copy keeps one event more than the cap, as the proof, so the outcome
    no longer depends on which events came first.
  - The per-member cap now counts by `seq` above the retirement line.
    The group's cap leaves out owner events. Checkpoints, and a member's
    lowest `left` not yet replayed, count toward no cap; that `left` is
    never dropped after 30 days.
  - The owner's server signs a `checkpoint` once it keeps more than
    50,000 events above the line. It raises the owner with all its
    events, then the members with the most events, each up to its last
    event older than 30 days, at most 50 per checkpoint.
  - A copy replays from the selected checkpoint's state document
    (`wire.ComputeGroupFrom`; `ComputeGroup` without one). It drops the
    retired events that "What a copy keeps" doesn't name.
  - A checkpoint that would be selected waits, outside the list, until
    its document comes; the copy asks the member that passed it on.
  - `group-sync` sends `checkpoint` and reads `state`. Served, it answers
    a caller that selects another checkpoint with this copy's
    checkpoints, retired events and document, then each member's events
    from its line on.
  - Proofs against the owner (two checkpoints at one `ownerSeq`, a line
    lowered) freeze its owner events, except its checkpoints.
  - In `wire`: `CheckpointDocument`, `Checkpoints`, `Lines`, `Selected`,
    `OwnerProofs`, `OverflowDay`, `StateHash`, `CoveredHash`,
    `ReadStateDocument`, the `Retired` verdict with `EventResult.Standing`,
    and the vectors' `overflow`, `checkpoint` and `lines` cases.
- `group-sync` pages with a cursor (msfp-spec a67f31c, decision 13;
  groups 8.1). An answer with `more` carries `next`. The caller sends it
  back as `after`, with the same `checkpoint` and `have`, until `more` is
  false. The state document comes on the first page only. A served
  `after` that this server can't go on from (its selected checkpoint
  changed, or the value isn't its own) is answered as if absent. Before,
  a caller that selected another checkpoint got only the first 500
  events and missed the rest.
- A wrong document proves the owner misbehaved, and any copy can check it
  (msfp-spec efb38d0 and 2cc4330, decisions 14 to 17; groups 3.7, 6,
  8.5).
  - A `checkpoint` names the one it started from in `from`.
  - Its document counts proofs and the caps of a day among its own events
    only: an overflow above the watermarks takes its member out in the
    replays that follow, not in the document. No retired event counts in
    it.
  - A copy that selects a checkpoint while still holding every event it
    covers, and the document it started from, replays them. When that
    doesn't give the checkpoint's document, it keeps the proof (the
    group record's new `wrong`) and freezes the owner from that
    `ownerSeq` on.
  - It names the proof in `proofs`, in `group-sync` answers and in a
    `group-push` to its paired members. A member that lacks it fetches it
    with the new `group-proof` call (the checkpoints and documents first,
    then the covered events, 500 a page with a cursor), checks it, keeps
    it and names it in turn. A copy keeps one, the lowest `ownerSeq`.
    Only a checkpoint the owner signed at its `ownerSeq` proves
    anything: a fetched proof about another's is dropped (before, any
    member could sign one over a wrong document and freeze the owner).
  - In `wire`: `Event.From`, `Checkpoint.From` and `Covered`,
    `WrongDocument`, `ComputeGroupFrozen`, and the vectors'
    `wrongDocument` cases.
- MSFP Media's owner's decisions 14 to 19 of 2026-11-29 (vectors from
  msfp-media 1e50e99): a requested `versionId`, in `play` and in a music
  queue entry, may be any string; one that names none of the copies,
  malformed or not, plays the first copy, and only a non-string is
  refused (14, 15; the viewer's side keeps a queue entry whose asked
  `versionId` was out of form). A transcode that converts nothing (video
  `copy` or no video, and audio `copy` or no audio track) takes no
  transcode, a track's `audioCodec` `copy` among them (16). Video `copy`
  of a copy whose overall rate is above step 6's cap (the request's,
  `transcode.maxBitrateKbps`, the own cap and the pairing's
  `bitrateKbps`; a `durationMs` of 0 above any cap) is refused, 409
  `target-refused` (19). `transcode.burnSubtitle` on a music track, in
  the request or a queue entry, is ignored whatever it holds (18). An
  answer's `audioTrack` that isn't a string still refuses the answer, one
  of another form is cleared (17, unchanged).
- MSFP's decision 23 (msfp-spec 5dfd3f8): a link's group pools are tried
  oldest group first, in the order this server made or joined them
  (a group record's new `since`; groups kept by a former version count as
  the oldest), after its own limits. Decisions 21 and 22 were already
  followed (audio counted apart with `audioStreams`, `audioStreams` 0
  refusing music; the most generous limits with 0 the largest for
  `bitrateKbps`, `downloadKbps` and `downloadsPerDay`); tests for them.
- `limits` in a `libraries` answer: a member that isn't an integer (null
  included) is ignored alone, the others kept; before, the whole object
  was ignored (msfp-spec 3ad95df). Vectors from msfp-spec 3ad95df.
- The example share-folder keeps the baseline it converts within a
  play's cap: the video at most three quarters of it (`-maxrate`), the
  audio at most 128 kbit/s; before, it converted but ignored the cap's
  value (as msfp-dotnet's ShareFolder).

## v0.12.0 (2026-11-29): hostile peers bounded, groups capped, playback ended at use

### Security
- Groups: caps on what a copy keeps (MSFP groups section 3.2): at most
  100 events of one member dated in one UTC day, 10 of them `profile`,
  10,000 of one member in all, 100 not ready per member and 1,000 per
  group, 100,000 per group. New events are taken by member and seq, after
  those kept; one left out comes again with a later sync (and a sync
  that left events out for now calls again). Before, one member could
  grow every copy without bound.
- Groups: the state each group's events give is kept, keyed by the set of
  events, and computed again only when they change; whether a key is a
  member's (who is heard on `group-pair`) is a lookup in the members'
  keys. Before, every call replayed the list (every signature verified
  again), and a stranger's signed `group-pair` replayed every group.
- Groups: mail is capped per sender, at twice the group's members, and
  past 1,000 the mail dropped is the soonest to expire of the sender that
  has the most (MSFP groups section 5); its `expires` is read as at most
  30 days after it arrived. Before, one member could push everyone's mail
  out, newcomers' requests included. Mail whose sender or recipient is no
  longer a member is dropped; a mail to this server it handled is
  remembered until it expires and not kept again, so a request handled
  doesn't come back to the panel (nor to automatic acceptance) once
  pushed out; `group-pair` answers only a request or answer not expired
  (MSFP groups section 8.3); what was sent, used and handled is forgotten
  once expired.
- Groups: dates follow seqs (MSFP groups section 3.5): an event dated
  before its member's event of the seq before doesn't count, and this
  server dates its own events no earlier than its last, whatever its
  clock says. Before, an admin could date `joined` events on past days
  and get past the daily invitation cap.
- Groups: a `joined` doesn't count when its `newMember` is a banned or a
  current member's key under any of its keys (its member ID, or a key a
  counted `rotated` moved it to, MSFP groups section 3.3); `group-join`
  refuses (`409`) a peer banned under any key of its history. Before, a
  banned member that rotated got back in by its new key, and a member
  could be named twice.
- Groups: a group code stops working when its maker loses the right to
  invite (MSFP groups section 2): `pair` checks it, as `group-join` did.
- Redeeming a code no longer lifts a block before the operator decides:
  the block stays while the server waits, a refusal leaves it, and only
  `Accept` lifts it (MSFP core section 7.4).
- Groups: a request from a member this server holds in a pairing not
  settled (waiting for an operator, or suspended) is dropped, and
  `group-pair` never adds the group to such a pairing (MSFP groups
  section 4.1). Before, the pairing gained the group as a relation.
- A paired peer can no longer grow what is kept of it without bound:
  its titles kept stay within `Config.MaxPeerTitles` (new; 1,000,000 by
  default and at most). A changes reading that would pass it is undone
  page by page and fails, and the next reading is whole. A whole reading
  now comes at least daily even when the peer answers with changes, so
  titles its `gone` never named are dropped all the same.
- A whole list is staged in the store page by page instead of held in
  memory until its last page (new optional `ReadingTx`: `StagePeerTitles`,
  `CommitReading`, `DropStaged`, `CountPeerTitles`; the shipped stores
  implement it). A reading that fails halfway still changes nothing.
  At most 2 catalogs are read at once.
- A relayed file keeps the copy's `mediaType` only when it is a `video/`
  or `audio/` type; any other (`text/html`, `image/svg+xml`,
  `application/mp4`) is relayed as `application/octet-stream` (MSFP Media
  fetching 3, as revised). Every media answer, relayed (`NewHTTPSink`)
  or served under a ticket, carries `X-Content-Type-Options: nosniff`
  and `Content-Security-Policy: sandbox; default-src 'none'`.
- One peer holds at most 2 of the server's 4 slots for playlists,
  subtitles and fonts, and 2 of its 4 for sheets; a small read (read
  whole) is cut when, after 5 seconds, it comes slower than 64 KiB a
  second; a read of media is cut when it waits for the peer 30 seconds.
  A segment relayed without a Content-Length is cut at 256 MiB (one
  announcing more is refused).

### Fixed
- Groups: an `unbanned` lifts its ban's cut too (MSFP groups section
  3.5): a member unbanned and invited again counts its later events.
  Before, its events after the ban's `lastSeq` never counted, so it had no
  profile and could never link. The group vectors carry the case, and an
  event dated before its predecessor.
- Groups: a ban or a dissolution received is passed on before the group
  is dropped here (MSFP groups section 6): the members it goes to are
  taken first.
- Groups: `group-sync`'s answer is sorted by member, then seq, before its
  cap of 500 (MSFP groups section 8.1).
- Groups: `group-pair`'s callers that aren't peers have a nonce memory of
  their own, apart from servers using a code (MSFP groups section 8).
- `image`, `previews` and `lyrics` of a title this server sent to the
  peer and no longer holds for it are refused `404 gone`, as `play` is
  since v0.11.1 (MSFP Media base 4); one never sent stays `not-found`. On
  the viewer's side, a `gone` refusal of any call has the peer's titles
  read again (`ErrGone`).
- A playback past its idle limit or its life is ended at its next
  request, not only by the 30-second sweep (MSFP Media playing 5): a
  progress then gets `410` and doesn't revive it, a media request `404`.
- The play's bitrate cap is handed to the host's `Start`
  (`StartRequest.MaxBitrateKbps`) for a play only, 0 for a download or a
  scan (MSFP Media playing 2.2 step 6).
- A signed `404 not-found` on a part's call sends a hello at once while
  this server can be called too (in the background, at most once a
  minute to a peer; MSFP core section 9.2), so that a peer that ended the
  pairing unheard is seen gone. Before, only a server that can't be
  called did.
- `wire.Meaning` reads a `500` on play as not playable (MSFP Media base
  4, playing 2.5), as `ReadPlayRefusal` and `Play` do.
- A copy with no audio track carries its video alone (MSFP Media playing
  2.7): a remux to `video/mp2t` or `video/mp4` is served, a transcode's
  audio targets are ignored (an unknown codec too), a transcode with
  `videoCodec` `copy` converts nothing and takes no transcode, and the
  baseline has no audio (`Served.Audio` empty): H.264 within it is a
  remux. Before, these were refused `target-refused` or `server-busy`.
  The master playlist's `CODECS` and `BANDWIDTH` of such a copy are
  filled from its video alone.
- A copy whose `durationMs` is 0 has an unknown rate, never within a cap
  (MSFP Media video 3.2, playing 2.2 step 7): a play's `file` or `remux`
  under a cap is refused `409 delivery-refused`, and the baseline
  converts its picture. Before, it counted as within.
- An empty `title` in `progress` or `stop` is refused `400
  invalid-request`, before the playback's state (MSFP Media playing 3
  and 4).
- `gone` keys are kept up to 256 bytes (MSFP Media listing 3.3), as
  title keys, rather than 128.

### API
- `wire.Verifier.OwnMemory`: requests it names (group-pair's) from keys
  that aren't a known server's go in a nonce memory of their own.
- `wire.GroupState.LastDate` and `MemberByKey`.
- `GroupRecord.Spent` and `Handled` (`MailMark`): used and handled mail,
  until it expires; `GroupRecord.Used`, from earlier versions, is read
  once and moved to `Spent`.

## v0.11.2 (2026-11-29): groups: events and answers only from their own member

### Security
- Groups: an event is kept only when its `signer` is one of its
  `member`'s keys (its member ID, or a key its own verified `rotated`
  events give), worked out before the replay (MSFP groups section 3.2,
  item 4). Before, an event claiming another member, signed with the
  claimer's own key and ahead of that member's seq, waited as pending:
  it still ranked in the daily invitation cap, so one member could push
  real invitations past the cap and strip members out of the group on
  every copy, and it raised that member's highest seq, so one forged event
  froze any member, the owner included (no ban, no leave, no dissolve).
  Such events are now forged at once, dropped and never passed on. An
  event signed with a new key whose `rotated` event hasn't arrived isn't
  kept either; it comes again with a later sync. The group vectors carry
  both attacks.
- Groups: an `answer` mail is acted on only when it answers a request
  this server sent that member, not expired, and when that member isn't
  blocked nor refused (MSFP groups section 4.2). Before, any member could
  send an unasked answer, and the receiver called `group-pair` and
  linked with it, lifting a block (the blocked and refused checks ran
  for requests only).

## v0.11.1 (2026-11-28): a play of a title no longer held is refused gone

### Fixed
- A play of a title this server sent to the peer and no longer holds for
  it is refused `404 gone`, not `404 not-found` (MSFP Media playing 2.2
  step 3, base 4); the peer then drops the title and reads the titles
  again. A title never sent to that peer (never held, or in a library not
  offered to it) stays `not-found`, so it learns of no title it couldn't
  see. The record is the catalog's own (`Tx.Sent`).

## v0.11.0 (2026-11-28): MSFP Media's vectors split and the owner's decisions of 2026-11-28

### Changed
- The baseline is in MPEG-TS segments (MSFP Media playing 2.7):
  `wire.Served.Segments` says mp2t for it. The share-folder example
  makes the baseline with ffmpeg (the streams copied into MPEG-TS) when
  a file's HLS copy is of mp4 segments.
- Without delivery, the baseline leaves no stream unchanged when the
  copy's overall rate is above the play's cap: the video (the audio, for
  a copy with no video) is converted (MSFP Media playing 2.7: the cap
  wins). `wire.Serve` used to remux such a copy when it was within the
  baseline.
- A body holding a number past the range of an IEEE 754 double (1e400,
  -1e400) is refused, request or answer (MSFP Media base 2.2); a number
  too small for one still reads as 0.
- The test vectors follow the split of MSFP Media's: wire/testdata/msfp/v0
  is msfp-spec's vectors/v0, wire/testdata/media/v0 msfp-media's
  vectors/v0. Tests run base.json's json, integers and base64url cases,
  and listing.json's answerBound.

## v0.10.0 (2026-11-27): MSFP Media (proposal 19)

MSFP's media language is now MSFP Media version 0, which MSFP carries
between servers. Doc comments cite the language's rules as MSFP Media's
(base, listing, playing, fetching, video, music) and the federation's as
MSFP's. The wire changes below don't talk with v0.9.0 on every point
(draft rules: no compatibility between drafts).

### Added

- `progressSeconds` in play's answer: the engine as owning server sends
  `Config.ProgressSeconds` (45 to 120, 60 by default) and ends a
  playback idle for twice it; as viewer's server it reports at the
  interval each answer gave. `wire.PlayAnswer.ProgressSeconds`,
  `wire.ProgressInterval`, `wire.IdleLimit`, `wire.MinProgressSeconds`,
  `wire.MaxProgressSeconds`, `wire.DefaultProgressSeconds`.
- `paused` in progress: sent by the engine (`Progress`'s `paused`), read
  as a boolean (another type: 400), passed to the host as
  `Report.Paused`. `wire.Report.Paused`, `wire.ReportOutcome.Paused`.
- `replaces` in play: `PlayRequest.Replaces` now names the old playback
  to the peer instead of stopping it first (a playback on another peer
  is still stopped first); on a 200 the peer ends it, and the engine
  forgets it. As owning server, the engine counts a play and the one it
  replaces as one (a play frees its stream and transcode, a download its
  download but not the day's count, a scan nothing), ends the old one
  with `EndReplaced`, and tells the host `StartRequest.Replaces`.
  `Restart` of a live playback replaces it. `wire.PlayRequest.Replaces`
  (malformed: 400), `wire.LimitUse.Without`.
- `target-refused` (409): a target the source doesn't make (a remux's
  media type or a segment format that can't carry the copy, a transcode
  codec, a range, a copy no segment format carries, a subtitle to burn);
  `delivery-refused` is now for the delivery as such. `ErrTargetRefused`,
  `wire.ProblemTargetRefused`; a host's `Start` may return it.
- The language's other refusals: `wire.ProblemGone` (`ErrGone` on
  `Play`; the peer's titles are read again), `wire.ProblemUnreachable`
  (a host's `Start` returning `ErrUnreachable` answers 503 unreachable),
  `wire.ProblemTicketRefused`; `wire.Temporary`, `wire.LanguageProblem`,
  `wire.Meaning` (a type read by its status when not known) and
  `wire.ReadPlayRefusal` (what a caller tells its viewer).
- `instead` on delivery-refused and target-refused: `Instead(err)` gives
  what the peer would serve instead; `wire.Instead`, `wire.ReadInstead`,
  `wire.MaxInstead`.
- `titles`: `libraries` optional (absent: every library offered), the
  `kind` and `under` filters, `since` ignored with `under`, a changes
  answer filtered by kind (its `gone` too). `wire.TitlesRequest`,
  `wire.ReadTitlesRequest`, `wire.ErrTitlesRequest`, `wire.TitleFilter`
  (`Passes`, `UnderPrefix`, `Changes`, `None`), `wire.FilterFacts`,
  `wire.SinceAllowed`, `wire.KnownKind`. The engine as viewer's server
  still asks for its wanted libraries, unfiltered.
- `msfpMedia` in the discovery document: `[0]` when a part that carries
  MSFP Media is listed. `wire.Discovery.MSFPMedia`,
  `wire.MSFPMediaVersions`.
- The capability list's types and forms, for a host serving its own
  players with MSFP Media (MSFP refuses it; the engine never sends one,
  and matching a copy against it is the host's): `wire.Capabilities`,
  `wire.VideoCapability`, `wire.AudioCapability`, `wire.PlayReader`
  (`Read`, with `Capabilities` and `Purposes`),
  `wire.PlayRequest.Capabilities`, `wire.Asked.Capabilities`.

### Changed

- `wire.ReadPlay` refuses `capabilities` with 400 (it was an unknown
  member, ignored).
- `wire.Serve` and `Encoders.CheckCodecs` refuse targets with
  `target-refused`; hosts matching `ProblemDeliveryRefused` match both.
- `wire.IdleEnd` is the idle limit at the default interval (still 2
  minutes); a playback's own is `wire.IdleLimit` of its answer's
  `progressSeconds`.
- The title of `delivery-refused` is "This delivery is refused".
- The vectors are msfp-spec's of proposal 19 (with the `replaces`,
  `refusals`, `titleOffer` and `titleRequests` groups).

## v0.9.0 (2026-11-26)

### Added

- The media rules a host also applies to its own players, exported so
  that it applies them once: `wire.ServeSubtitle` and
  `wire.SubtitleServing` (how a subtitle track is served apart, video
  section 5.3), `wire.CopiedVideoCodecs`, `wire.KeptVideoRange`,
  `wire.FixedAudioCodecs` and `Copy.BitsPerSecond` (what a master
  playlist says of a copy's streams, media section 3.1),
  `wire.StretchEarlyMs` (subtitle parts, media section 3.4), and
  `wire.Problem` with every problem type of core section 8.2
  (`wire.ProblemNotSupported`, `ProblemRotationRefused`,
  `ProblemRateLimited` and `ProblemInternal` are new).

### Changed

- The master playlist's attributes the engine fills: a copied picture's
  codecs string as mp4 segments carry it (`hev1` written `hvc1`, `avc3`
  `avc1`), Dolby Vision's `SUPPLEMENTAL-CODECS` with its compatibility
  brand (`dvh1.08.06/db1p`) and only in mp4 segments, Dolby Vision
  profile 5 as its own codecs string, `VIDEO-RANGE=PQ` for a copied
  Dolby Vision picture with no transfer told, and the fixed codecs
  strings of an audio track whose own isn't in the catalog.

## v0.8.1 (2026-11-24)

### Fixed

- A library no longer wanted, then wanted again before any reading of
  that peer (two `SetWants` close together), left its titles out: the
  next reading asked only for changes since the last one, and a host
  that drops a library's titles as soon as it's no longer wanted (as
  Overfin does) never got them back. Any change of what is wanted now
  makes the next reading whole.

## v0.8.0 (2026-11-24): the revision of version 0 (proposals 16 and 17)

MSFP version 0 is revised, and stays a draft until version 1: titles
carry their copies, plays ask a delivery and a purpose (downloads and
scans), extras and local titles are shared, and a copy's file is served
by byte ranges. Proposal 17 (neutrality), as frozen on 2026-11-22
(msfp-spec a6865a7), then makes the protocol carry facts in outside
vocabularies (IANA media types, RFC 6381, ITU-T H.273, the DASH roles,
MusicBrainz's types) and MSFP's registry, with open lists; drops every
field that is only safe through guidance, said twice, or that the
receiver can work out; builds every media URL from a ticket; and leaves
the choices to the viewer's server: no capabilities, a defined
baseline. Servers on the draft before (v0.7.1 and before) and on the
revised one don't pair with each other: move every server at once. The
migration guide at the end of this section says what hosts change; its
last part is proposal 17's, and wins where the parts before name a
member it removed.

### Changed by proposal 17

- One rule for unknown values (`wire.Token`, `wire.IsMediaType`, MSFP
  core section 8.5): open fields take tokens, or media types, kept as
  they are when unknown; an optional malformed member is dropped alone,
  a required one drops its holder. No list of names in the package: the
  registry (spec/registry.md) is the authority.
- Copies (`wire.Copy`): `MediaType` (the file's media type) replaces
  `Container`; codec and subtitle tokens are the registry's (ffprobe's
  `codec_name`); `Codecs` (RFC 6381, `+` allowed, no `/`) is required
  for h264, hevc, av1, vp9, aac and dts (`wire.RequiresCodecs`) and read
  by `wire.ReadCodecs` (profile, tier, level, chroma, constraints, AAC's
  object type, the Dolby Vision string rebuilt from the base 4CC and
  `dv`; the parts consumers ignore left out); `Colour` is H.273 code
  points (`*int`, 2 never kept) with `FullRange`; `HDR` holds
  enhancement layers only (`hdr10plus`); `VideoDV` loses `BL` and
  `RPU`; new `RefFrames` (h264), `Objects` (`dolby-atmos`, `dts-x`),
  subtitle `Role`, `EndMs`, `PreviewLayout`; `Parts` is a count; track
  IDs are the stream's index in the file. Gone: `Name`, `BitrateKbps`
  (the overall rate is `Size` × 8 / `DurationMs`), `Added`, `Previews`,
  `CopyPart`, a track's `Title`, `Profile`, `Layout`, `FileIndex`,
  `CodecTag`, `Level`, a segment's `Final`, `wire.SortCopies`,
  `BetterCopy`, `PlainLabel`, `MaxCopyName`.
- Titles carry no kind on the wire (their key names it), libraries no
  kind (`Library.Kind`, `WantedLibrary.Kind`, `ShownLibrary.Kind`,
  `wire.LibraryKind` gone), extras no name; `ids` are sent only on
  episodes and on titles keyed under `tvdb` (`wire.VideoOtherID`).
- Music: copies take `MediaType` (no `Name`, `Added`, `BitrateKbps`),
  up to 16; no `SortName`; `ReleaseType` is now `PrimaryType` and
  `SecondaryTypes` (MusicBrainz's); `ids` only on `mb` titles, `isrc` and
  `acoustid` gone; a track's artists, names, dates and genres leave only
  when they differ from its album's. Lyrics: no `Synced`, `Offset`,
  `DisplayArtist`, `DisplayTitle` (`wire.Lyrics.Synced()` tells it from
  the lines).
- play's request: `MediaType` (`video/mp2t`, `video/mp4`, `audio/…` for
  a copy with no video) replaces `Container`; transcode targets take
  `copy` (`wire.CodecCopy`) and a `Range` (`sdr`, `keep`); no
  `AudioLanguage`, `SubtitleLanguage`, `SubtitleTrack`; queue entries
  are objects with their own `VersionID` and delivery
  (`msfp.QueueEntry`, `wire.QueueAsk`). Progress carries no `paused`.
- The owning side no longer chooses: the copy is the one `versionId`
  names, else the first; the audio the one `audioTrack` names, else the
  file's default (`wire.PickCopy`, `wire.DefaultAudio`). `wire.Serve`
  decides what is served (the defined baseline, H.264 High 4.1 8-bit SDR
  BT.709 and AAC-LC stereo 48 kHz, each stream within it left
  unchanged; remux segment formats; copied streams; ranges) and is
  passed to the host (`StartRequest.Served`, `QueuedCopy.Served`).
- play's answer carries a `ticket`, `protocol`, `subtitles` (`id`,
  `form`, `ass`), `fontCount`, `scanBytes` (scans) and no URL, track,
  length or trickplay: the viewer's side builds every URL from the
  peer's stream root and the ticket (`wire.StreamURL`, `SubtitleURL`,
  `FontURL`, `SheetURL`, `QueueURL`, `ImageURL`), never fetching an
  address a peer wrote. The owning side serves exactly those names
  (playlists' names only once a playlist gave them) and `404`s past the
  counts. `previews` answers `{ticket, etag}`, `image` `{ticket}`.
- Previews: the layout is the catalog's (`wire.PreviewLayout`,
  `Copy.PreviewLayout`); `CopyInfo.Trickplay` and `msfp.Trickplay` are
  gone; sheets are fetched on demand (`Engine.PreviewSheet`) under the
  playback's ticket or a previews ticket, cached by etag and layout;
  `Engine.Previews`, which fetched every sheet ahead, is gone.
- `RemotePlayback`: `Subtitles`, `Fonts`, `Sheets`, `ScanBytes`; its
  `DurationMs` and `MimeType` come from the catalog's copy. Gone:
  `AudioTracks`, `SubtitleTracks`, `SubtitleTrack`, `ForcedTracks`,
  `ForcedTrack`, `BurnedTrack`, `SubtitleStretchSeconds` (it is
  `wire.StretchSeconds`), `Trickplay`, and the `Track` type.
- Limits: no `scanBytes`; a pool's `Limits.ScanBytes` is its own scan
  cap, stated in each scan's answer (`wire.ScanCap`).
- Groups: no name in a mail nor in `group-pair`: a member's name is its
  profile's.
- The file is served and relayed with the copy's own `mediaType`
  (`wire.RelayedFileType`); `Started.MimeType` and
  `StartedEntry.MimeType` are gone.
- The master playlist: the engine fills `CODECS`, `RESOLUTION`,
  `VIDEO-RANGE`, `SUPPLEMENTAL-CODECS`, `BANDWIDTH` and `CHANNELS
  "16/JOC"` that the copy's facts tell when a stream is served
  unchanged, and logs the required ones still missing.

### Removed by proposal 17

- `Config.ChooseCopy`, `ChooseTracks`, `CopyName`, `TrackTitle` and
  their defaults, `wire.ChooseCopy`, `ChooseAudio`, `PlayCopy`,
  `RemuxContainers`, `TranscodeTargets.WithBaseline`, `wire.StreamBase`,
  `ReadTrickplay`, `Previews`, `Trickplay`, `Limits.ScanCap`.

### Added by proposal 17

- `wire.ReadCodecs`, `Codecs`, `RequiresCodecs`, `PlayableAsIs`,
  `CodecsString`; `wire.IsMediaType`, `SameContainer`,
  `PairedSubtypes`; `wire.Serve`, `Served`, `Encoders.Ranges`,
  `Encoders.Segments`, `DefaultSegments`, `Encoders.Carries`,
  `Encoders.CheckCodecs`, `InBaselineVideo`, `InBaselineAudio`;
  `wire.Asked`, `ServedSubtitle`, `ServedForms`, `PlayAnswer.URLs`;
  `wire.PreviewsAnswer`; `wire.QueueAsk.Request`, `MusicRemuxTypes`;
  `wire.MusicCopy.AsCopy`; `CopyInfo.Forms` (the form of a track whose
  format video section 5.4 doesn't list); `Engine.PreviewSheet`.
- Package `describe`: a media file to a `wire.Copy` with ffprobe.
  `Sniff` (the media type from the first bytes; only those types are
  probed), `AudioOrVideo`, `CanonicalType`, `ContainerType`, `Demuxer`;
  `Prober.Probe` (real path, regular file opened read-only and handed to
  the child, `-f` forced, file protocol only, bounded probe, time and
  output; a run without data, then the codec records of the video and
  AAC streams; `Nice` lowers each child's priority), `NeedsFrames` and `ReadFrames` (HDR10+, the alternative
  transfer SEI); `ParseAVC`, `ParseHEVC`, `ParseAV1`, `ParseVP9`,
  `ParseAudioConfig`, `HEVCString`, `VideoCodecs`, `AudioCodecs`;
  `Shape` and `Prober.Describe`; `Probe.Raw` (ffprobe's output without
  path or attachments) and `Parse` (kept outputs read again).
  examples/share-folder uses it, and now lists the subtitle tracks inside
  its files (not served apart: `CopyInfo.NotApart`), at most 64 a copy
  (the file's own, then the .vtt beside it), and reads .avi files too.

### Changed

- The host calls given a copy's handle for a peer are given the peer
  and the host's libraries offered to it (`PeerRef.Libraries`, sorted):
  `Playback.Describe(ctx, peer, copy)`, `StartRequest.Peer`,
  `Lyrics.Lyrics(ctx, peer, copy)` and `Media.Serve(ctx, peer, handle,
  …)` (a playback's media: those offered when it started). A handle can
  then name the copy alone, wherever its files are, and the version ID
  a peer sees stays the same when a file moves to another library: the
  host resolves the handle to a file in one of those libraries, and
  answers `ErrNotFound` when the copy is in none. Not a protocol change.
  examples/share-folder serves its folder only to a peer offered it.
- Titles carry their copies: `VideoTitle.Copies` and `MusicTitle.Copies`
  are `wire.Copy` and `wire.MusicCopy`, each copy's ID the host's handle
  (the engine sends the version ID `play` gives). `VideoTitle.Audio`,
  `Subtitles`, `Pictures`, `Video`, `Picture` and `BestPicture` are gone:
  `BestCopy`, `AudioLanguages` and `SubtitleLanguages` work them out from
  the copies. `MusicTitle` has music's new description (`SortName`,
  `ReleaseType`, `Compilation`, `Date`, `OriginalDate`, `Genres`,
  `Image`), no `Year` or `DurationMs`.
- Playback and media (step B2): `play` takes the title's copies as the
  catalog sends them; `Catalog.Copies` and `msfp.Copy` are gone, and
  `Playback.Describe` gives only what the catalog doesn't say
  (`CopyInfo`: previews' layout, fonts, tracks not served apart).
  `StartRequest` carries `Purpose`, `Delivery`, `Container`, `Transcode`,
  `AudioRenditions` and a music `Queue`; `Started` its `Queue`;
  `Playback.Progress` takes a `Report` (with `At`, `Title`, `Stop`,
  `Late`). `MediaPath` has `MediaASS`, `MediaFont`, `Whole`, `Entry` (a
  queue entry's stream) and `OfCopy`; for `MediaFile` the engine resolves
  the range against the copy's size and writes the headers itself.
  `Limits` gains `Downloads`, `DownloadsPerDay`, `DownloadKbps`,
  `ScansPerDay`. `Capabilities` is `wire.Capabilities`. The remote
  `Track` has no `Label`; `RemotePlayback` has no `Segments` (copies
  carry them) and gains `Purpose`, `Delivery`, `Etag`, `Size`,
  `CopyChanged`, `BurnedTrack`, `Fonts`, `Queue`.
- Media answers `HEAD` and other methods with `405` and `Allow: GET`;
  the file by byte ranges with its exact size and `ETag`; playlists only
  complete, their renditions the copy's audio tracks.
- `titles` pages are bounded by size too (5,000 titles, 3 MiB), `next`
  set whenever titles remain; copies are cleaned before they leave (names
  and track titles only when they are labels).
- The owning side re-encodes the host's preview sheets before they
  leave, checked against the layout (one outside it isn't sent); serves
  each playlist the same on every fetch under a ticket (the first kept);
  answers `HEAD` and other methods with `405` on every media URL form,
  whatever the ticket (live, ended or never given: the fallback of
  `StreamHandler` hears `GET` only there).
- A scan's cap counts the bytes sent: a range is held against it while
  it is served, and what wasn't sent is given back.
- A download's pace follows `Config.Clock`, and its timers when it has
  some (`Timers`).
- Example: one library, `folder`, of films and series (`-films` is now
  `-folder`); extras, local titles, previews, copies described with
  ffprobe; commands `local`, `group-local`, `limits`, `download`,
  `late`, `previews`.

### Added

- Extras (`VideoTitle.ExtraType`, `Name`), sent only with their title,
  and gone with it; the `tvdb` and `local` keys; a local title's
  description (`Name`, `Year`, `Image`).
- `SetLocal` and `SetGroupLocal` (`PeerView.Local`, `GroupView.Local`):
  local titles shared, per pairing and per group, off by default.
- Downloads and scans (`PurposeDownload`, `PurposeScan`): a download's
  ticket of 24 hours without the idle rule, its reads paced at
  `downloadKbps`; a scan's of 10 minutes, its reads within 32 MiB.
  `ReportOffline` sends a download's late reports; `Restart` reads a file
  on under a new playback of the same etag (`ErrCopyChanged` otherwise);
  `PlayingTrack` names the queued track playing. `ErrDeliveryRefused`.
- The `previews` call (`Previews`, sheets fetched before a first play)
  and the `lyrics` call (`TrackLyrics`; a host's `Lyrics` gives them).
- The `image` call: a host's `Images` gives a local title's image,
  served under a ticket of its own; `TitleImage` asks a peer for one,
  checked and re-encoded. `OpaqueKeyPart` makes opaque parts of keys.
- `DownloadsTx` and `DownloadRecord`: downloads kept in the store for
  their late reports, both sides, so a restart keeps them; the shipped
  stores implement it (a `state.json` from before reads as none kept).
- `Timers`: what a test's `Clock` implements so that the engine's waits
  follow it.
- Why a peer's titles weren't read: `PeerView.Reading` (a
  `LastReading`: when the last reading ended, its `Failure`, and for a
  signed refusal its problem type), and `CatalogReadEnded.Failure` and
  `Refusal`. `ReadFailure` is a closed set of codes, the same in
  msfp-dotnet (`ReadFailure`), never holding an address or anything the
  peer wrote: `unreachable`, `timeout`, `certificate-refused`,
  `refused-unsigned`, `refused`, `not-paired`, `suspended`, `uncallable`,
  `no-common-version`, `catalog-off`, `older-draft`,
  `answer-not-understood`, `internal`. A peer still on the draft before
  this revision used to read as an empty catalog: its answers are now
  recognised (libraries and titles with a `kind`, films, episodes and
  tracks without `copies`), and the reading fails as `older-draft`
  (`ErrUnreachable`), keeping what was kept before.

### Fixed

- With the change log kept by the engine, a titles answer given while
  the refresh that `CatalogChanged` starts in the background was still
  reading the host's titles came from the log as it was: a changes
  reading with nothing in it, the change seen only at the next reading.
  The answer now waits for that refresh.

### Migration guide

**A host that shares (the owning side):**

1. `Catalog.Titles` gives each film, episode and extra its copies
   (`VideoTitle.Copies`, `wire.Copy`; a music track's `MusicCopy`), best
   first: the copy's ID is your handle (it never leaves), its
   `DurationMs`, `Container`, exact `Size`, an `ETag` that changes when
   and only when its bytes change, its `AudioTracks` (may be empty), and
   what else your media server knows. Series and seasons carry none.
   Remove `Catalog.Copies`.
2. `Playback.Describe` gives only `CopyInfo`: the previews' layout, the
   fonts of ASS tracks, the tracks you can't serve apart.
3. `Playback.Start` reads `Purpose`, `Delivery`, `Container`,
   `Transcode`, `AudioRenditions` and a music `Queue` from the
   `StartRequest`; it answers `ErrDeliveryRefused` for a delivery it
   won't make, and fills `Started.Queue` for a queue.
4. `Playback.Progress` takes a `Report`: `At`, `Title`, `Stop`, and
   `Late` for a download's late report after its playback ended.
5. `Media.Serve`: for `MediaFile` the engine gives the exact range and
   writes the headers itself; serve the bytes. New paths: `MediaASS`,
   `MediaFont`, `Whole` (a whole text track), `Entry` (a queue entry's
   stream), and `OfCopy` (a sheet under a previews ticket: the handle is
   the copy's). Playlists are complete (`VOD`, `#EXT-X-ENDLIST`), their
   audio renditions named by the copy's track IDs. Sheets are JPEGs
   within the layout; the engine re-encodes them.
   `Playback.Describe`, `Lyrics.Lyrics` and `Media.Serve` take the
   `PeerRef` the call is made for, after the context; with
   `StartRequest.Peer`, its `Libraries` are the libraries offered to the
   peer: resolve a copy's handle to a file in one of them.
6. Extras: titles of kind `extra`, keyed `<film, series or season
   key>/x/<opaque>`, with `ExtraType` and an optional `Name` (theme
   songs and videos too, since proposal 17).
7. Local titles: `movie/local/<opaque>`, `series/local/<opaque>`, with
   `Name`, `Year` and `Image`; make `<opaque>` with `OpaqueKeyPart`.
   Implement `Images` to give their images. The operator shares them per
   pairing (`SetLocal`) and per group (`SetGroupLocal`); show the
   switches in your panel, off by default.
8. Downloads and scans: `Limits` gains `Downloads`, `DownloadsPerDay`,
   `DownloadKbps` and `ScansPerDay`, all 0 (none) by default: show them
   in your panel.
9. A store of your own implements `DownloadsTx`, or downloads' late
   reports don't survive a restart.
10. Your own clients' `HEAD` on media: answer it on a route of your own;
    the engine answers `405` on its stream route, your tickets there
    included.

**A host that plays peers' titles (the viewer's side):**

1. Read copies from the titles kept (`BestCopy`, `AudioLanguages`,
   `SubtitleLanguages` replace `Audio`, `Subtitles`, `Pictures`,
   `Video`, `Picture`, `BestPicture`); build your library from them,
   never by reading a peer's file.
2. `PlayRequest` gains `Purpose`, `Delivery`, `Container`, `Transcode`,
   `AudioRenditions` and `Queue`; on `ErrDeliveryRefused`, ask again
   with another delivery, or none.
3. `RemotePlayback` gains `Purpose`, `Delivery`, `Etag`, `Size`,
   `CopyChanged`, `BurnedTrack`, `Fonts` and `Queue`; `Segments` is gone
   (the copy carries them), and so is a `Track`'s `Label`.
4. To present a copy as a file of your own: answer your clients' `HEAD`
   from the catalog (its size and etag); when a read fails, `Restart`
   reads on under a new playback of the same etag (`ErrCopyChanged`
   otherwise).
5. Downloads: send their late reports with `ReportOffline`, for 30 days.
   Previews before a first play: `Previews`; lyrics: `TrackLyrics`;
   local titles' images: `TitleImage`, shown as the owner's. Music:
   `PlayingTrack` names the queued track playing.

**Proposal 17, a host that shares:**

1. Describe each copy in outside vocabularies, as facts: `MediaType`
   read from the file's first bytes (the ISO BMFF brand table of the
   registry, the EBML DocType, the TS packet size; `audio/…` when there
   is no picture but cover art), the registry's codec and subtitle
   tokens (ffprobe's `codec_name`), `Codecs` for h264, hevc, av1, vp9,
   aac and dts at least (built from your media server's profile and
   level or the file's records: the `describe` package does it
   from ffprobe), `Colour` as H.273 numbers with `FullRange` (the
   implementers' notes map ffmpeg's names), `DV` whenever there is Dolby
   Vision, `HDR` only `hdr10plus`, `Objects`, `RefFrames`, exact
   values; track IDs `a<n>`/`s<n>` with n the stream's index. Drop
   names, titles, bitrates, dates, profiles, layouts and file indexes.
2. `ETag` changes when and only when the bytes change.
3. Put the previews' layout on the copy (`PreviewLayout`), not in
   `CopyInfo`; a change of it is a change of the title.
4. The first copy is the one played when a peer names none; the audio
   the file's default when it names none. There are no choice or name
   hooks.
5. `Playback.Start`: read `MediaType` (a remux's segment format,
   `Served.Segments`), `Transcode` (`copy` streams left unchanged, a
   `Range` to make) and `Served` (what the engine decided, the
   baseline's streams left unchanged when within it); no
   `SubtitleTrack`. Queue entries carry their own delivery. Set
   `Config.Encoders` (codecs, ranges, the codecs your segment formats
   carry). In fMP4 segments write HEVC `hvc1`, Dolby Vision `dvh1`
   (`dav1` on AV1), parameter sets out of band; give each master
   playlist variant `BANDWIDTH`, `CODECS` and, with video,
   `RESOLUTION`, plus `VIDEO-RANGE` and `SUPPLEMENTAL-CODECS` where
   they apply. Drop `Started.MimeType`.
6. Serve every subtitle track of a format video section 5.4 lists in
   its form; list in `NotApart` those you can't, and don't list in the
   catalog an external track you can't serve apart; give `Forms` for
   other formats you serve apart.
7. A pool's scan cap is `Limits.ScanBytes` (32 MiB suggested); it is
   no longer sent in limits.
8. Drop `Library.Kind` and extras' `Name`.

**Proposal 17, a host that plays peers' titles:**

1. Choose the copy (`VersionID`), the audio (`AudioTrack`) and the
   delivery from the copy's facts and your device: a copy whose media
   type, codec or 3D layout you don't know, or whose `Codecs` can't be
   read (`wire.PlayableAsIs`, `wire.ReadCodecs`), is one you can't play
   as it is: ask a `remux` (`MediaType` `video/mp2t` or `video/mp4`), a
   `transcode` (registry tokens, `copy` for a stream your device plays,
   `Range` `keep` for HDR), or nothing for the baseline.
2. Choose the subtitles yourself, among the copy's tracks and
   `RemotePlayback.Subtitles` (served apart); name one only to burn it
   in.
3. Label copies and tracks from their facts (height, range, edition,
   codecs; role, flags, channels, objects); show "recently added" from
   the day you first saw a copy; type an empty library by its first
   titles; show an extra by its type and a number.
4. Fetch previews only for a copy someone opened, with
   `PreviewSheet`; never for a whole library.
5. A scan's cap is `RemotePlayback.ScanBytes`.
6. Music queues are `[]QueueEntry`, each with its own copy and
   delivery if you like; a track's absent artists, dates and genres are
   its album's.

## v0.7.1 (2026-11-21)

### Added

- `CodeText`: a live code's text again, to copy or send once more, built
  with this server's address and key now.


## v0.7.0 (2026-11-21)

### Added

- What this server shows from a group is one choice for the whole group:
  everything its members offer it, but the libraries hidden with
  `SetGroupShows`; `GroupShows` lists each member's libraries and whether
  they're shown. What is read of a server is what it is shown
  individually (`SetWants`, while the individual relation holds) plus what
  its groups show of it.

- `PeerView.JoiningGroup`: a server waiting with one of our group's
  invites is a request to join that group, for the panel to show there.
- `HostLibraries`: this server's libraries, for a panel creating or
  joining a group with what it shares.

### Changed

- Automatically accepting new members (`SetGroupAnswer` true) accepts a
  request as soon as it arrives: the group's `waitDays` changes nothing
  (groups section 4.1). Requests already waiting when it is turned on
  are accepted too, by the engine's loop (`Run`).
- `SetWants` no longer counts for a server known only through a group:
  what its groups show does.


## v0.6.0 (2026-11-21)

Relations (MSFP core section 7.7, proposal 14): the operator manages why
two servers are linked, not the link. A link lasts while one relation
holds it: the individual relation, which both sides want, or a group.

### Added

- `individual` in `hello`: whether this side wants the individual
  relation. `AskIndividual` asks a peer linked through a group for it, or
  accepts its ask, or keeps a link a dissolution left to the operator;
  `EndIndividual` ends it or withdraws the ask; `RefuseIndividual` refuses
  an ask, privately. `PeerView` says `Individual`, `IndividualAsked`,
  `IndividualAsks` and `KeepChoice`; `RelationsChanged` tells the panel.
- `BlockPeer`: ends a link whatever holds it, and keeps the peer away from
  every group.

### Changed

- A plain code gives the individual relation; a group's code gives the
  group relation only, so the inviter is no longer an individual
  pairing of the newcomer's.
- `LeaveGroup(ctx, id, ask)`: the links only the group held end, but
  those in `ask`, asked for the individual relation first, which stay
  until their operators answer. They no longer become pairings by hand.
  Another member's `left` ends such a link on this side too.
- `keepPairings` on a dissolution leaves each link only the group held
  to each side's operator (`KeepChoice`), instead of making it a pairing
  by hand.
- Only a block keeps a server away from groups. `End` still records the
  keys for the signed 404, but a server ended so can be linked again
  through a group. Keys forgotten before this version aren't marked
  blocked: a server blocked before is no longer kept away from groups.
- Offers and limits of the individual relation count only while both
  sides want it.
- `ByHand` in `PeerView` is now `Individual`, under its former name.

### Example

- `individual`, `end-individual` and `block`.


## v0.5.0 (2026-11-21)

### Added

- "No way in" (groups section 6). `GroupView.NoWayIn` says when this
  server has no pairing through a group that has other members. Nothing
  reaches those members from here, and nothing reaches here from them.
  `GroupsCutBy(peer)` lists the groups that ending a pairing would cut
  off, so a panel can say so before it ends.
- A member back in (groups section 2). A member with no pairing through a
  group to a code's maker can use a new code for the group: by `pair`, or
  by `group-join` when the two are paired some other way. Nobody signs
  `joined`; once the maker accepts, the pairing gains the group, and
  events and mail flow again.

### Fixed

- An owner event replayed without counting didn't take its `ownerSeq`, so
  every later owner event waited forever and the owner could no longer
  act in the group. It happened when, for example, the owner named an
  admin who was leaving at the same moment, with the `left` replayed
  first. It now takes its `ownerSeq` as any replayed event takes its `seq`
  (groups section 3.5).

### Changed

- A request mail is refused with `ErrNoWayIn` when this server has no
  pairing through the group, where before it was kept but could never
  leave. `RequestMember` returns that error, and any other error from its
  request, instead of only logging it.

### Example

- `groups` says when a group has no way in.

## v0.4.1 (2026-11-21)

### Fixed

- After a stolen key, a member's group events could stay missing on some
  members for up to 10 minutes (until the next `group-sync`), and every
  event after them with them: the `revoked` and `rotated` events were
  pushed while the peers' `revoke` and `rotate` calls were on their way,
  and a peer that still held this server suspended refused them. Now, as
  soon as a peer moves to this server's new key, the engine runs
  `group-sync` with it for each group they share, which pushes what it
  lacks. The same covers a plain rotation.

### Example

- `admin <group> <member>`, `ban <group> <member>` and `dissolve <group>`.

## v0.4.0 (2026-11-20)

MSFP is renumbered version 0, a draft until version 1 (msfp-spec proposal
13): the engine speaks core 0 and every part at 0, signs with the labels
`msfp-0 …`, and makes codes `msfp-pair-0.…`. It doesn't talk to servers
of the former version 1. The vectors are the spec's `vectors/v0/`.

Pairing codes have the layout of core section 5.1 of version 0: a flag
byte after the expiry, and for a group's code the group's ID and name
(`wire.Code.Group`, `wire.Code.GroupName`). `wire.MaxCodeLifetime`: a
code works 30 days at most.

Groups (MSFP groups part): `CreateGroup`, `Groups`, `Group`,
`MakeCodeWith` (uses, lifetime, a group), `AcceptRequest`,
`RefuseRequest`, `LiftRefusal`, `RequestMember`, `SetGroupAnswer`,
`SetGroupOffers`, `GroupOffers`, `SetGroupPool`, `SetAdmin`, `SetHeir`, `GiveGroup`,
`SetGroupSettings`, `Ban`, `Unban`, `LeaveGroup`, `DissolveGroup`,
`Block`. The calls `group-sync`, `group-push` and `group-pair`; the part
`groups`. A store keeps groups by implementing `GroupsTx` (the shipped
stores do). A link's offers and limits are what it has by hand and what
each of its groups gives it; a playback counts against the first pool
with room. `PeerRecord` gains `Groups`, `NotByHand`, `GroupOffers`,
`Pools` and `JoiningGroup`; `CodeRecord`, `Uses` and `Group`.
`PeerView` gains `Groups` and `ByHand`; `CodeView`, `Uses` and `Group`;
`CodePreview`, `Group` and `GroupName`. Errors `CodeOptions`,
`NoGroups`, `NoRight`, `NotMember`. Events `GroupRequestWaiting`,
`GroupJoined`, `GroupChanged`, `GroupLeft`. `GroupMemberView.Refused` and
`Asked`; `GroupBanView` with the banned server's `Name` and `Fingerprint`
(`wire.GroupState.WasBanned`).

A server already paired with a group code's maker joins through the
pairing (MSFP groups section 8.4, `group-join`): `RedeemCode` calls it
instead of `pair`, `ReadCode` no longer refuses such a code, and the
maker's operator answers with `AcceptJoin` or `RefuseJoin`
(`GroupView.Joins`, event `GroupJoinWaiting`). Unanswered, it is dropped
after 30 days on both sides; `LeaveGroup` gives up earlier. Error
`AlreadyMember`. `wire.JoinProof`, `wire.CheckJoinProof`.

A group's state is the same for every copy that kept the same events,
whatever order they arrived in (MSFP groups sections 3.2 and 3.5):
`wire.ComputeGroup` replays them all, `wire.CheckEvent` is what a copy
checks before keeping one, `wire.Verdict` and `wire.EventResult` say
whether each counts. `GroupState.Apply` is gone; `GroupState.Highest`
gives the seq a member signs next. Events that don't count are kept and
passed on too; `GroupRecord.Held` is no longer written (its events are
read as kept ones). `wire.ErrHeld` and `wire.ErrKept` are gone. Rotation
and revocation statements in group events are read by their exact member
names.


## v0.3.0 (2026-11-19)

An episode keyed by its TMDB episode ID carries `place`, its season and
episode in TMDB's numbering, required (MSFP video sections 3, 3.1 and
4.1, settled on 2026-11-19).

API changes since v0.2.0:

- `VideoTitle.Place` (`*Place`, `{Season, Episode}`): the host fills it
  for each of its episodes keyed `series/tmdb/<id>/e<episode id>`, with
  TMDB's current numbers (season 0 to 9,999, episode 0 to 99,999). Such
  an episode without a place, or with numbers out of range, isn't sent;
  `Place` on any other title isn't sent. A new place is a change of the
  title: a changes reading sends it again.
- A peer's episode keyed by its TMDB episode ID without a valid `place`
  is skipped; a kept one has `Place` set. `place` on other titles is
  ignored.
- `wire.Place`, `wire.MaxPlaceSeason`, `wire.MaxPlaceEpisode`;
  `wire.VideoTitle.Place`. vectors/v1/video.json updated from msfp-spec.

## v0.2.0 (2026-11-18)

MSFP's platform neutrality, decided on 2026-11-18 (msfp-spec's
api/platforms.md), so that hosts on media servers other than Jellyfin
fit.

API changes since v0.1.0:

- `CopyInfo.Parts`: the files a copy is made of, played one after the
  other as one (0 or 1: one file). A copy of several parts is served as
  `hls`: the engine refuses a `Started` with `file` for it (the host's
  playback is stopped, the peer gets a `500`).
- `StartRequest.Parts`: the copy's parts, as `Describe` said (1 for one
  file), for the host's choice of the protocol.
- `wire.SentTag`, `wire.SentTags`: a media server's language code as
  MSFP sends it: an ISO 639-2 code, /B or /T, of a language with an ISO
  639-1 code as that code (`fre`, `fra` → `fr`; `fre-ca` → `fr-CA`), in
  BCP 47's case conventions; `und`, `mul`, `zxx`, `mis` not sent. Tested
  against `languageCodes` in vectors/v1/strict.json.
- The engine sends the host's languages through them: titles' `Audio`
  and `Subtitles`, tracks' `Language`, `Info`'s languages, and a copy's
  `Audio` when it chooses the copy. A host may give its media server's
  codes as they are.
- `Segment.EndMs` 0 is an end the host doesn't know (credits that run to
  the end): the engine sends the copy's `DurationMs`.
- Documented, no change in code: a host lists only the subtitle tracks
  it can serve (a title's `Subtitles` the same), the default audio is the
  file's, `Role` is best effort.

## v0.1.0 (2026-11-18)

The MSFP v1 engine for Go, extracted from Overfin.
