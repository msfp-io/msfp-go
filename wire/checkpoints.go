package wire

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Overflow proofs and checkpoints (MSFP groups sections 3.2 and 3.7,
// proposal 20): a member over its day's cap is proved by its events; the
// owner's checkpoints retire what they cover, from a state document the
// replay starts from.

// EventCheckpoint is the owner's checkpoint (groups section 3.7).
const EventCheckpoint = "checkpoint"

const (
	// MaxStateDocument is a state document's size at most.
	MaxStateDocument = 512 * 1024
	// MaxEventsPerDay and MaxProfilesPerDay are what a member signs in one
	// UTC day at most: more is overflow (groups section 3.2).
	MaxEventsPerDay   = 100
	MaxProfilesPerDay = 10
)

// StateDocument is a checkpoint's state document (groups section 3.7).
type StateDocument struct {
	Group    string           `json:"group"`
	OwnerSeq int64            `json:"ownerSeq"`
	Owner    string           `json:"owner"`
	Heir     string           `json:"heir,omitempty"`
	Name     string           `json:"name"`
	Settings GroupSettings    `json:"settings"`
	Members  []DocumentMember `json:"members"`
	Bans     []string         `json:"bans"`
	Out      []DocumentOut    `json:"out"`
}

// DocumentMember is a member in a state document: its last replayed
// event's seq and date (0: none yet), the ownerSeq that named it admin,
// and the ID of the joined that named it (none for the founder).
type DocumentMember struct {
	ID     string `json:"id"`
	Seq    int64  `json:"seq"`
	Date   int64  `json:"date"`
	Admin  int64  `json:"admin,omitempty"`
	Joined string `json:"joined,omitempty"`
}

// DocumentOut is a member out of the group by a proof: "equivocation" or
// "overflow".
type DocumentOut struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// Retired is the verdict of an event at or below its member's retirement
// line (groups section 3.7): it no longer counts. Standing says whether a
// copy keeps it all the same.
const Retired Verdict = 4

// Checkpoint is a checkpoint kept, signed by the owner at its ownerSeq.
type Checkpoint struct {
	ID         string
	OwnerSeq   int64
	State      string
	Watermarks map[string]int64
	From       string // the checkpoint it started from; "": founded
	Covered    string
}

// better says whether a is selected before b: the highest ownerSeq, then
// the lowest ID.
func (a Checkpoint) better(b Checkpoint) bool {
	return a.OwnerSeq > b.OwnerSeq || (a.OwnerSeq == b.OwnerSeq && a.ID < b.ID)
}

// Better says whether checkpoint a would be selected before b.
func (a Checkpoint) Better(b Checkpoint) bool { return a.better(b) }

// ownerAt gives, from the owner events kept, who owned the group at each
// ownerSeq: the founder, changed by each owner event below it. At one
// ownerSeq, the owner's event with the lowest ID takes it.
func ownerAt(events []*kept, keys map[string]map[string]bool) func(int64) string {
	founder := ""
	bySeq := map[int64][]*kept{}
	for _, k := range events {
		if k.ev.Type == EventFounded {
			founder = k.ev.Member
		} else if isOwnerEvent(k.ev.Type) && k.ev.OwnerSeq > 1 && keys[k.ev.Member][k.ev.Signer] {
			bySeq[k.ev.OwnerSeq] = append(bySeq[k.ev.OwnerSeq], k)
		}
	}
	seqs := make([]int64, 0, len(bySeq))
	for s := range bySeq {
		seqs = append(seqs, s)
	}
	slices.Sort(seqs)
	type transfer struct {
		at    int64
		owner string
	}
	var transfers []transfer
	at := func(k int64) string {
		o := founder
		for _, t := range transfers {
			if t.at < k {
				o = t.owner
			}
		}
		return o
	}
	for _, s := range seqs {
		l := bySeq[s]
		slices.SortFunc(l, func(a, b *kept) int { return strings.Compare(a.id, b.id) })
		for _, k := range l {
			if k.ev.Member != at(s) {
				continue
			}
			if k.ev.Type == EventOwner && k.ev.Target != "" {
				transfers = append(transfers, transfer{s, k.ev.Target})
			}
			break
		}
	}
	return at
}

// checkpointsOf are the checkpoints kept that the owner at their ownerSeq
// signed, with one of its keys.
func checkpointsOf(events []*kept, keys map[string]map[string]bool) []Checkpoint {
	at := ownerAt(events, keys)
	var out []Checkpoint
	for _, k := range events {
		ev := k.ev
		if ev.Type != EventCheckpoint || ev.OwnerSeq < 2 || ev.Watermarks == nil || !keys[ev.Member][ev.Signer] || ev.Member != at(ev.OwnerSeq) {
			continue
		}
		wm := map[string]int64{}
		for m, v := range ev.Watermarks {
			if v >= 1 {
				wm[m] = v
			}
		}
		out = append(out, Checkpoint{ID: k.id, OwnerSeq: ev.OwnerSeq, State: ev.State, Watermarks: wm, From: ev.From, Covered: ev.Covered})
	}
	return out
}

// Lines are each member's retirement line: the highest seq any
// checkpoint gives it (groups section 3.7).
func Lines(cps []Checkpoint) map[string]int64 {
	lines := map[string]int64{}
	for _, c := range cps {
		for m, v := range c.Watermarks {
			lines[m] = max(lines[m], v)
		}
	}
	return lines
}

// Selected is the checkpoint the replay starts from: the highest
// ownerSeq, then the lowest ID; false without one.
func Selected(cps []Checkpoint) (Checkpoint, bool) {
	if len(cps) == 0 {
		return Checkpoint{}, false
	}
	best := cps[0]
	for _, c := range cps[1:] {
		if c.better(best) {
			best = c
		}
	}
	return best, true
}

// OwnerProof is a pair of checkpoints that proves the owner misbehaved:
// "equivocation" (one ownerSeq) or "regression" (a member lower in the one
// of higher ownerSeq; a member a checkpoint leaves out is never lower).
type OwnerProof struct {
	Kind string
	IDs  [2]string
	From int64 // the lowest ownerSeq in the proof: the owner is frozen from it on
}

// OwnerProofs are the proofs the checkpoints hold, sorted by kind, then IDs.
func OwnerProofs(cps []Checkpoint) []OwnerProof {
	var out []OwnerProof
	for i, a := range cps {
		for _, b := range cps[i+1:] {
			ids := [2]string{a.ID, b.ID}
			if ids[1] < ids[0] {
				ids[0], ids[1] = ids[1], ids[0]
			}
			if a.OwnerSeq == b.OwnerSeq {
				out = append(out, OwnerProof{"equivocation", ids, a.OwnerSeq})
				continue
			}
			lo, hi := a, b
			if lo.OwnerSeq > hi.OwnerSeq {
				lo, hi = hi, lo
			}
			for m, v := range hi.Watermarks {
				if w, ok := lo.Watermarks[m]; ok && v < w {
					out = append(out, OwnerProof{"regression", ids, lo.OwnerSeq})
					break
				}
			}
		}
	}
	slices.SortFunc(out, func(x, y OwnerProof) int {
		return cmp.Or(strings.Compare(x.Kind, y.Kind), strings.Compare(x.IDs[0], y.IDs[0]), strings.Compare(x.IDs[1], y.IDs[1]))
	})
	return out
}

// CheckpointOf reads a checkpoint's envelope, without checking who signed
// it against the list: its ID, ownerSeq, state and watermarks.
func CheckpointOf(e Envelope) (Checkpoint, bool) {
	ev, _, id, err := readEnvelope(e)
	if err != nil || ev.Type != EventCheckpoint || ev.Watermarks == nil {
		return Checkpoint{}, false
	}
	return Checkpoint{ID: id, OwnerSeq: ev.OwnerSeq, State: ev.State, Watermarks: ev.Watermarks, From: ev.From, Covered: ev.Covered}, true
}

// Checkpoints are the checkpoints among envelopes that the owner at their
// ownerSeq signed.
func Checkpoints(group string, envs []Envelope) []Checkpoint {
	events := readKept(group, envs)
	return checkpointsOf(events, memberKeys(events))
}

// OverflowDay is the start (Unix seconds) of the earliest UTC day a
// member's events prove overflow on: more than 100 of that day, or more
// than 10 profiles, each signed with one of its keys, checkpoints and
// lefts left out (groups section 3.2); false when they prove none.
func OverflowDay(group, member string, envs []Envelope) (int64, bool) {
	events := readKept(group, envs)
	keys := memberKeys(events)
	d, ok := overflowDays(events, func(ev Event) bool { return keys[ev.Member][ev.Signer] })[member]
	return d, ok
}

func overflowDays(events []*kept, inForce func(Event) bool) map[string]int64 {
	type md struct {
		member string
		day    int64
	}
	all, profiles := map[md]int{}, map[md]int{}
	for _, k := range events {
		ev := k.ev
		if !inForce(ev) || ev.Type == EventCheckpoint || ev.Type == EventLeft {
			continue
		}
		d := md{ev.Member, dayStart(ev.Date)}
		all[d]++
		if ev.Type == EventProfile {
			profiles[d]++
		}
	}
	out := map[string]int64{}
	for d, n := range all {
		if n > MaxEventsPerDay || profiles[d] > MaxProfilesPerDay {
			if old, ok := out[d.member]; !ok || d.day < old {
				out[d.member] = d.day
			}
		}
	}
	return out
}

func dayStart(unix int64) int64 { return unix - ((unix%86400)+86400)%86400 }

// readKept reads the envelopes of a group, once each, sorted by ID.
func readKept(group string, envs []Envelope) []*kept {
	var events []*kept
	seen := map[string]bool{}
	for _, e := range envs {
		ev, b, id, err := readEnvelope(e)
		if err != nil || seen[id] || (ev.Type == EventFounded && id != group) || (ev.Type != EventFounded && ev.Group != group) {
			continue
		}
		seen[id] = true
		events = append(events, &kept{ev: ev, b: b, id: id})
	}
	slices.SortFunc(events, func(a, b *kept) int { return strings.Compare(a.id, b.id) })
	return events
}

// ReadStateDocument reads a state document, checking its size and form.
func ReadStateDocument(b []byte) (StateDocument, error) {
	var d StateDocument
	if len(b) == 0 || len(b) > MaxStateDocument {
		return d, errors.New("a state document of at most 512 KiB")
	}
	if err := DecodeJSON(b, &d); err != nil {
		return d, err
	}
	if d.Group == "" || d.Owner == "" || d.OwnerSeq < 2 {
		return d, errors.New("a state document without its group, owner or ownerSeq")
	}
	return d, nil
}

// StateHash is a state document's SHA-256, base64url: a checkpoint's state.
func StateHash(doc []byte) string {
	h := sha256.Sum256(doc)
	return Encode64(h[:])
}

// CoveredHash is a checkpoint's covered: SHA-256 of the IDs, 32 bytes
// each, in the order given.
func CoveredHash(ids []string) string {
	h := sha256.New()
	for _, id := range ids {
		b, _ := Decode64(id, 32)
		h.Write(b)
	}
	return Encode64(h.Sum(nil))
}

// baseline is where a replay starts from a checkpoint.
type baseline struct {
	doc     StateDocument
	retired []*kept // the events at or below their member's line, kept
	lines   map[string]int64
	sel     string // the selected checkpoint's ID
}

// restore sets a fresh state to the document's, with what the retired
// events it keeps say of the members: their names, keys, joins and bans.
func (s *GroupState) restore(b *baseline) {
	d := b.doc
	s.ID, s.Owner, s.Heir, s.OwnerSeq = d.Group, d.Owner, d.Heir, d.OwnerSeq
	s.Name = CleanText(d.Name, MaxGroupName)
	s.Settings = DefaultGroupSettings
	s.applySettings(&d.Settings)
	s.selected = b.sel
	s.lines = maps.Clone(b.lines)
	for _, m := range d.Members {
		gm := &GroupMember{ID: m.ID, Key: m.ID, Admin: m.Admin > 0, adminAt: m.Admin, joinedID: m.Joined}
		if m.Joined == "" {
			gm.joinedID = d.Group
		}
		s.Members[m.ID] = gm
		s.everMember[m.ID] = true
		if m.Admin > 0 {
			// Judged as of the checkpoint: an asOf at or below it finds
			// the document's admins (groups section 3.5, item 1).
			s.adminLog = append(s.adminLog, adminChange{0, m.ID, true})
		}
		s.dates[m.ID] = m.Date
	}
	for _, o := range d.Out {
		if !slices.Contains(s.Excluded, o.ID) {
			s.Excluded = append(s.Excluded, o.ID)
			s.outKind[o.ID] = o.Kind
		}
	}
	for m, l := range b.lines {
		s.seq[m] = max(s.seq[m], l)
		s.everMember[m] = true
	}
	bans := map[string]bool{}
	for _, id := range d.Bans {
		bans[id] = true
	}
	retired := slices.Clone(b.retired)
	slices.SortFunc(retired, func(x, y *kept) int {
		return cmp.Or(strings.Compare(x.ev.Member, y.ev.Member), cmp.Compare(x.ev.Seq, y.ev.Seq), strings.Compare(x.id, y.id))
	})
	for _, k := range retired {
		ev := k.ev
		switch ev.Type {
		case EventFounded:
			if m := s.Members[ev.Member]; m != nil && m.joinedID == k.id {
				m.Joined = ev.Date
			}
		case EventJoined:
			for _, m := range s.Members {
				if m.joinedID == k.id {
					m.Name, m.InvitedBy, m.Joined = CleanText(ev.Name, MaxGroupName), ev.Member, ev.Date
				}
			}
		case EventRotated:
			if old, ok := rotationFrom(ev); ok && old == s.keyAt(ev.Member, ev.Seq) {
				s.keys[ev.Member] = append(s.keys[ev.Member], keyFrom{ev.Seq, ev.Signer})
				if m := s.Members[ev.Member]; m != nil {
					m.Key = ev.Signer
				}
			}
		case EventRevoked:
			var st struct {
				Key string `json:"key"`
			}
			if DecodeEntry(ev.Statement, &st) == nil && ev.LastSeq != nil && s.memberKey(ev.Member, st.Key) {
				if r, ok := s.revoked[ev.Member]; !ok || *ev.LastSeq < r.seq {
					s.revoked[ev.Member] = keyFrom{seq: *ev.LastSeq, key: st.Key}
				}
			}
		case EventBanned:
			if bans[k.id] && ev.LastSeq != nil {
				s.Banned[ev.Target] = k.id
				s.Reasons[ev.Target] = CleanText(ev.Reason, MaxGroupReason)
				s.bannedAt[ev.Target] = *ev.LastSeq
				s.WasBanned[ev.Target] = GroupMember{ID: ev.Target, Key: s.keyAt(ev.Target, 1<<62)}
			}
		}
	}
	// The latest profile at or below the line is in force (section 3.3):
	// its name, over its joined's, and its mail keys.
	for _, k := range retired {
		if k.ev.Type != EventProfile {
			continue
		}
		if m := s.Members[k.ev.Member]; m != nil {
			s.latestProfile[k.ev.Member] = k.id
			if n := CleanText(k.ev.Name, MaxGroupName); n != "" {
				m.Name = n
			}
			if key, ok := Decode64(k.ev.EncryptionKey, 32); ok {
				m.EncryptionKey = key
			}
			if c, ok := Decode64(k.ev.NextCommitment, 32); ok {
				m.NextCommitment = c
			}
		}
	}
	for m := range s.highest {
		s.highest[m] = max(s.highest[m], b.lines[m])
	}
	for m, l := range b.lines {
		s.highest[m] = max(s.highest[m], l)
	}
}

// standing says whether a retired event is one a copy keeps (groups
// section 3.7, "What a copy keeps").
func standing(k *kept, s *GroupState, ownerOf func(int64) string, lineDay map[string]int64, givers map[string]bool, overflow map[string]int64, twice map[string]bool) bool {
	ev := k.ev
	switch {
	case ev.Type == EventCheckpoint:
		return k.id == s.selected || givers[k.id]
	case ev.Type == EventFounded, ev.Type == EventRotated, ev.Type == EventRevoked:
		return true
	case isOwnerEvent(ev.Type) && ev.OwnerSeq > 1 && ev.Member == ownerOf(ev.OwnerSeq):
		// The owner events: who owned the group at each ownerSeq.
		return true
	case ev.Type == EventBanned:
		return s.Banned[ev.Target] == k.id
	case ev.Type == EventJoined:
		for _, m := range s.Members {
			if m.joinedID == k.id {
				return true
			}
		}
	case ev.Type == EventProfile:
		if s.latestProfile[ev.Member] == k.id {
			return true
		}
	}
	if d, ok := lineDay[ev.Member]; ok && ev.Date >= d {
		return true // the line's day: counted toward the caps of a day
	}
	if d, ok := overflow[ev.Member]; ok && dayStart(ev.Date) == d {
		return true // the overflow proof
	}
	return twice[ev.Member+" "+itoa(ev.Seq)] // an equivocation's proof
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// ComputeGroupFrom is ComputeGroup with the selected checkpoint's state
// document (groups section 3.7): events at or below their member's line
// are Retired (Standing: kept all the same), and the replay starts from
// the document. Without the selected checkpoint's document, the replay
// starts from founded and every event counts as before a checkpoint.
func ComputeGroupFrom(group string, envs []Envelope, doc []byte) (*GroupState, map[string]EventResult) {
	return computeGroup(group, envs, doc, replayOpts{})
}

// ComputeGroupFrozen is ComputeGroupFrom with the owner also frozen from
// ownerSeq frozen on (0: by the checkpoints' proofs only): a wrong
// document the copy holds (groups section 3.7).
func ComputeGroupFrozen(group string, envs []Envelope, doc []byte, frozen int64) (*GroupState, map[string]EventResult) {
	return computeGroup(group, envs, doc, replayOpts{frozen: frozen})
}

// replayOpts are what a replay may add: upTo replays each member's events
// only up to its seq there (or its line), a checkpoint's replay, whose
// proofs and caps of a day count its own events only (groups section 3.7,
// "Making one"); floor raises the lines (a wrong document's check: the
// from document's seqs); frozen freezes the owner from that ownerSeq on.
type replayOpts struct {
	upTo, floor map[string]int64
	frozen      int64
}

func computeGroup(group string, envs []Envelope, doc []byte, o replayOpts) (*GroupState, map[string]EventResult) {
	upTo, floor := o.upTo, o.floor
	events := readKept(group, envs)
	// Only events signed with one of their member's keys are kept (section
	// 3.2, item 4): the others are forged, set aside before the cap, the
	// replay and the members' highest seq, ready or not.
	keys := memberKeys(events)
	var forged []*kept
	ours := make([]*kept, 0, len(events))
	for _, k := range events {
		if keys[k.ev.Member][k.ev.Signer] {
			ours = append(ours, k)
		} else {
			forged = append(forged, k)
		}
	}
	events = ours

	cps := checkpointsOf(events, keys)
	var base *baseline
	if sel, ok := Selected(cps); ok && doc != nil && StateHash(doc) == sel.State {
		if d, err := ReadStateDocument(doc); err == nil && d.Group == group && d.OwnerSeq == sel.OwnerSeq {
			base = &baseline{doc: d, lines: Lines(cps), sel: sel.ID}
			for m, l := range floor {
				base.lines[m] = max(base.lines[m], l)
			}
		}
	}
	rules := replayRules{base: base, overflow: map[string]int64{}, frozen: o.frozen}
	live := events
	if upTo != nil {
		live = nil
		for _, k := range events {
			if base != nil && k.ev.Seq <= base.lines[k.ev.Member] || k.ev.Seq <= upTo[k.ev.Member] {
				live = append(live, k)
			}
		}
	}
	if base != nil {
		for _, p := range OwnerProofs(cps) {
			if rules.frozen == 0 || p.From < rules.frozen {
				rules.frozen = p.From
			}
		}
		all := live
		live = nil
		for _, k := range all {
			if k.ev.Seq <= base.lines[k.ev.Member] {
				base.retired = append(base.retired, k)
			} else {
				live = append(live, k)
			}
		}
	}
	// A checkpoint's replay counts its own events only toward the caps of
	// a day and the proofs: never a retired one, nor one above its
	// watermarks (groups section 3.7, "Making one").
	proofEvents := events
	if upTo != nil {
		proofEvents = live
	}
	capRank := joinedRanks(proofEvents)
	// Overflow counts events under their member's key in force, not taken
	// away by a revoked: the replay's keys say which, so the replay starts
	// again with the overflow they give, as with the cuts.
	var c cuts
	var s *GroupState
	var results map[string]EventResult
	for range 8 {
		var next cuts
		s, results, next = replay(live, c, capRank, rules)
		over := overflowDays(proofEvents, s.inForce)
		if next.equal(c) && maps.Equal(over, rules.overflow) {
			break
		}
		c, rules.overflow = next, over
	}
	for m := range rules.overflow {
		s.exclude(m, "overflow")
	}
	if base != nil {
		// A late proof of equivocation among retired events: the member is
		// out all the same (section 3.2, "Late proofs").
		twice := map[string]bool{}
		bySeq := map[string][]*kept{}
		for _, k := range base.retired {
			if s.inForce(k.ev) {
				key := k.ev.Member + " " + itoa(k.ev.Seq)
				bySeq[key] = append(bySeq[key], k)
			}
		}
		for key, l := range bySeq {
			if len(l) > 1 {
				twice[key] = true
				if upTo == nil {
					s.exclude(l[0].ev.Member, "equivocation")
				}
			}
		}
		lineDay := map[string]int64{}
		for _, k := range base.retired {
			if k.ev.Seq == base.lines[k.ev.Member] {
				lineDay[k.ev.Member] = dayStart(k.ev.Date)
			}
		}
		ownerOf := ownerAt(events, keys)
		givers := map[string]bool{}
		for m, l := range base.lines {
			var ids []string
			for _, cp := range cps {
				if cp.Watermarks[m] == l {
					ids = append(ids, cp.ID)
				}
			}
			sort.Strings(ids)
			if len(ids) > 0 {
				givers[ids[0]] = true
			}
		}
		// The proofs against the owner are kept, as any proof.
		for _, p := range OwnerProofs(cps) {
			givers[p.IDs[0]], givers[p.IDs[1]] = true, true
		}
		for _, k := range base.retired {
			results[k.id] = EventResult{Event: k.ev, Verdict: Retired,
				Standing: standing(k, s, ownerOf, lineDay, givers, rules.overflow, twice)}
		}
	}
	for _, k := range forged {
		results[k.id] = EventResult{Event: k.ev, Verdict: Forged, Reason: "signer isn't one of its member's keys"}
	}
	return s, results
}

// inForce says whether an event is signed with its member's key in force
// at its seq, not taken away by a revoked.
func (s *GroupState) inForce(ev Event) bool {
	if !s.signedByMember(ev) {
		return false
	}
	r, ok := s.revoked[ev.Member]
	return !ok || ev.Signer != r.key || ev.Seq <= r.seq || ev.Type == EventRevoked
}

// exclude takes a member out by a proof, if it isn't already.
func (s *GroupState) exclude(member, kind string) {
	if slices.Contains(s.Excluded, member) {
		return
	}
	if _, was := s.Members[member]; !was && !s.everMember[member] {
		return
	}
	s.Excluded = append(s.Excluded, member)
	s.outKind[member] = kind
	s.remove(member)
}

// joinedRanks are each inviter's joined events of a UTC day, in date then
// ID order, among those kept (groups section 3.5).
func joinedRanks(events []*kept) map[string]int {
	capRank := map[string]int{}
	byDay := map[string][]*kept{}
	for _, k := range events {
		if k.ev.Type == EventJoined {
			day := k.ev.Member + " " + time.Unix(k.ev.Date, 0).UTC().Format(time.DateOnly)
			byDay[day] = append(byDay[day], k)
		}
	}
	for _, list := range byDay {
		slices.SortStableFunc(list, func(a, b *kept) int { return cmp.Compare(a.ev.Date, b.ev.Date) })
		for i, k := range list {
			capRank[k.id] = i
		}
	}
	return capRank
}

// replayRules are what proposal 20 adds to a replay.
type replayRules struct {
	base     *baseline
	overflow map[string]int64 // member -> its earliest overflow day
	frozen   int64            // the owner frozen from this ownerSeq on (0: not)
}

// Document is the state document of a state: members at their last
// replayed seq, the bans in force, the members out by a proof.
func (s *GroupState) Document(ownerSeq int64) ([]byte, error) {
	d := StateDocument{Group: s.ID, OwnerSeq: ownerSeq, Owner: s.Owner, Heir: s.Heir, Name: s.Name, Settings: s.Settings,
		Members: []DocumentMember{}, Bans: []string{}, Out: []DocumentOut{}}
	ids := make([]string, 0, len(s.Members))
	for id := range s.Members {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		m := s.Members[id]
		dm := DocumentMember{ID: id, Seq: s.seq[id], Date: s.dates[id]}
		if m.Admin {
			dm.Admin = max(m.adminAt, 1)
		}
		if m.joinedID != s.ID {
			dm.Joined = m.joinedID
		}
		d.Members = append(d.Members, dm)
	}
	for _, ban := range s.Banned {
		d.Bans = append(d.Bans, ban)
	}
	sort.Strings(d.Bans)
	for _, id := range s.Excluded {
		d.Out = append(d.Out, DocumentOut{ID: id, Kind: cmp.Or(s.outKind[id], "equivocation")})
	}
	slices.SortFunc(d.Out, func(a, b DocumentOut) int { return strings.Compare(a.ID, b.ID) })
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxStateDocument {
		return nil, errors.New("msfp: a state document over 512 KiB")
	}
	return b, nil
}

// LastReplayed is a member's last replayed seq and its date.
func (s *GroupState) LastReplayed(member string) (int64, int64) {
	return s.seq[member], s.dates[member]
}

// CheckpointDocument is what the owner signs a checkpoint at ownerSeq
// with (groups section 3.7): the state document of a replay of each
// raised member up to its watermark, every other member up to its line,
// and covered, over the events between each raised member's line and its
// watermark. doc is the selected checkpoint's document (nil: none). Each
// watermark is above its member's line, and its member's events up to it
// are all replayed.
func CheckpointDocument(group string, envs []Envelope, doc []byte, watermarks map[string]int64, ownerSeq int64) (state []byte, covered string, err error) {
	if len(watermarks) == 0 {
		return nil, "", errors.New("msfp: a checkpoint raises at least one member")
	}
	lines := map[string]int64{}
	if cps := Checkpoints(group, envs); len(cps) > 0 {
		if sel, _ := Selected(cps); doc == nil || StateHash(doc) != sel.State {
			return nil, "", errors.New("msfp: the selected checkpoint's document is missing")
		}
		lines = Lines(cps)
	}
	for m, w := range watermarks {
		if w <= lines[m] {
			return nil, "", errors.New("msfp: a watermark at or below its member's line")
		}
	}
	s, results := computeGroup(group, envs, doc, replayOpts{upTo: watermarks})
	var ids []*kept
	for id, r := range results {
		w, raised := watermarks[r.Event.Member]
		if !raised || r.Event.Seq <= lines[r.Event.Member] || r.Event.Seq > w {
			continue
		}
		if r.Verdict != Counted && r.Verdict != Refused {
			return nil, "", errors.New("msfp: an event under a watermark isn't replayed")
		}
		ids = append(ids, &kept{ev: r.Event, id: id})
	}
	for m, w := range watermarks {
		if s.seq[m] != w {
			return nil, "", errors.New("msfp: a member's events up to its watermark aren't all replayed")
		}
	}
	slices.SortFunc(ids, func(x, y *kept) int {
		return cmp.Or(strings.Compare(x.ev.Member, y.ev.Member), cmp.Compare(x.ev.Seq, y.ev.Seq), strings.Compare(x.id, y.id))
	})
	list := make([]string, len(ids))
	for i, k := range ids {
		list[i] = k.id
	}
	state, err = s.Document(ownerSeq)
	return state, CoveredHash(list), err
}

// Line is a member's retirement line: 0 before any checkpoint (groups
// section 3.7).
func (s *GroupState) Line(member string) int64 { return s.lines[member] }

// SelectedCheckpoint is the ID of the checkpoint the replay started from;
// "" for none.
func (s *GroupState) SelectedCheckpoint() string { return s.selected }

// WrongDocument checks a proof of a wrong document against the owner
// (groups section 3.7): cp and its state document doc; from, the
// checkpoint cp's from names, and its document fromDoc (nil: cp has no
// from, it started from founded); covered, the envelopes cp's covered
// names. own are the copy's own events: it reads the members' keys there,
// and its events at or below their member's seq in the from document.
// true: the replay of the covered events alone, from fromDoc, doesn't
// give doc, or one of them is out of cp's range: the owner misbehaved. An
// error: these make no proof to check (a hash that isn't cp's, an event
// whose signature the copy can't check yet).
func WrongDocument(group string, own []Envelope, cp Envelope, doc []byte, from *Envelope, fromDoc []byte, covered []Envelope) (bool, error) {
	ev, _, _, err := readEnvelope(cp)
	c, ok := CheckpointOf(cp)
	if err != nil || !ok || ev.Group != group {
		return false, errors.New("not a checkpoint of the group")
	}
	if StateHash(doc) != c.State {
		return false, errors.New("the document isn't the checkpoint's")
	}
	if _, err := ReadStateDocument(doc); err != nil {
		return false, errors.New("the checkpoint's document can't be read: " + err.Error())
	}
	floor := map[string]int64{}
	var envs []Envelope
	switch {
	case c.From == "" && from == nil:
		fromDoc = nil
	case c.From != "" && from != nil:
		f, ok := CheckpointOf(*from)
		if !ok || f.ID != c.From || StateHash(fromDoc) != f.State {
			return false, errors.New("the from checkpoint or its document isn't the one the checkpoint names")
		}
		d, err := ReadStateDocument(fromDoc)
		if err != nil || d.Group != group || d.OwnerSeq != f.OwnerSeq {
			return false, errors.New("the from document can't be read")
		}
		for _, m := range d.Members {
			floor[m.ID] = m.Seq
		}
		for m, w := range f.Watermarks {
			floor[m] = max(floor[m], w)
		}
		envs = append(envs, *from)
	default:
		return false, errors.New("the from checkpoint isn't the one the checkpoint names")
	}
	evs := readKept(group, covered)
	if len(evs) != len(covered) {
		return false, errors.New("an event covered twice, of another group, or not well formed")
	}
	// The owner's: signed by the owner at its ownerSeq with one of its
	// keys, as the copy's events and those covered say. Any member can sign
	// a checkpoint; only the owner's prove anything against it.
	ownerCP := false
	for _, x := range Checkpoints(group, append(slices.Concat(own, covered), cp)) {
		ownerCP = ownerCP || x.ID == c.ID
	}
	if !ownerCP {
		return false, errors.New("not a checkpoint the owner signed")
	}
	slices.SortFunc(evs, func(x, y *kept) int {
		return cmp.Or(strings.Compare(x.ev.Member, y.ev.Member), cmp.Compare(x.ev.Seq, y.ev.Seq), strings.Compare(x.id, y.id))
	})
	ids := make([]string, len(evs))
	for i, k := range evs {
		ids[i] = k.id
	}
	if CoveredHash(ids) != c.Covered {
		return false, errors.New("the events aren't those the checkpoint covers")
	}
	// The copy's events at or below the from document's seqs: the keys,
	// and what the replay from that document reads of the members.
	for _, e := range own {
		k, _, _, err := readEnvelope(e)
		if err == nil && k.Type != EventCheckpoint && k.Seq <= floor[k.Member] {
			envs = append(envs, e)
		}
	}
	keys := memberKeys(append(readKept(group, envs), evs...))
	for _, k := range evs {
		if !keys[k.ev.Member][k.ev.Signer] {
			return false, errors.New("an event signed with a key the copy doesn't hold yet")
		}
	}
	for _, k := range evs {
		w, raised := c.Watermarks[k.ev.Member]
		if !raised || k.ev.Seq > w || k.ev.Seq <= floor[k.ev.Member] {
			return true, nil
		}
	}
	s, _ := computeGroup(group, append(envs, covered...), fromDoc, replayOpts{upTo: c.Watermarks, floor: floor})
	got, err := s.Document(c.OwnerSeq)
	if err != nil {
		return true, nil // over 512 KiB: no document of theirs
	}
	a, errA := ReadStateDocument(got)
	b, errB := ReadStateDocument(doc)
	if errA != nil || errB != nil {
		return true, nil
	}
	return !reflect.DeepEqual(a, b), nil
}
