package msfp

import (
	"context"
	"github.com/msfp-io/msfp-go/wire"
	"time"
)

// For the tests of package msfp_test: the late ends of a change of key,
// called by hand, as if learnt after the next change began.

// FinishRotationForTest is finishRotation: the change away from old
// ends, if it is still the one under way.
func (e *Engine) FinishRotationForTest(ctx context.Context, old []byte) (bool, error) {
	return e.finishRotation(ctx, old)
}

// PeerMovedForTest is peerMoved: peer id knows us by current now.
func (e *Engine) PeerMovedForTest(ctx context.Context, id string, current []byte) bool {
	return e.peerMoved(ctx, id, current)
}

// WaitForTest waits for the work the engine started in the background
// (confirmations of peers' new addresses, discovery documents fetched).
func (e *Engine) WaitForTest() {
	// Until no background work runs, twice in a row a few milliseconds
	// apart: work started by another engine's call may begin meanwhile.
	for quiet := 0; quiet < 2; {
		if e.bgActive.Load() == 0 {
			quiet++
		} else {
			quiet = 0
		}
		time.Sleep(3 * time.Millisecond)
	}
}

// FetchBaseForTest is fetchBase: the base path address's discovery
// document gives ("" for the default).
func (e *Engine) FetchBaseForTest(ctx context.Context, address string) string {
	return e.fetchBase(ctx, address)
}

// CallForTest sends peer id a call with the body in, as the engine
// does, and gives the status of its signed answer, read into out.
func (e *Engine) CallForTest(ctx context.Context, id, call string, in, out any) (int, error) {
	p, err := e.peerRecord(ctx, id)
	if err != nil {
		return 0, err
	}
	r, err := e.call(ctx, p, call, in, out, false)
	return r.status, err
}

// TouchForTest notes a use of a peer's playback here, as a progress
// does.
func (e *Engine) TouchForTest(id string) {
	e.plays.mu.Lock()
	pb := e.plays.byID[id]
	e.plays.mu.Unlock()
	if pb != nil {
		e.used(pb)
	}
}

// SyncGroupsForTest reads every group's list now, and accepts the requests
// that waited their days.
func (e *Engine) SyncGroupsForTest(ctx context.Context) { e.syncGroupsNow(ctx, true) }

// GroupEnvelopesForTest is a group's kept events, as envelopes.
func (e *Engine) GroupEnvelopesForTest(ctx context.Context, id string) []wire.Envelope {
	var out []wire.Envelope
	_ = e.cfg.Store.Read(ctx, func(tx Tx) error {
		g, err := tx.(GroupsTx).Group(id)
		if g != nil {
			out = envelopes(g.Events, g.Held)
		}
		return err
	})
	return out
}

// SeedGroupForTest makes an empty record of a group, as a newcomer has
// before the list comes.
func (e *Engine) SeedGroupForTest(ctx context.Context, id string) error {
	return e.cfg.Store.Update(ctx, func(tx Tx) error {
		g := GroupRecord{ID: id, Me: wire.Encode64(e.current().Public()), Pool: *e.cfg.NewPairing}
		if err := e.newMailKey(&g); err != nil {
			return err
		}
		return tx.(GroupsTx).PutGroup(g)
	})
}

// EmptyGroupForTest drops every event of this server's copy of a group,
// and its state document, and keeps the rest (its keys among them).
func (e *Engine) EmptyGroupForTest(ctx context.Context, id string) error {
	return e.cfg.Store.Update(ctx, func(tx Tx) error {
		gt := tx.(GroupsTx)
		g, err := gt.Group(id)
		if err != nil {
			return err
		}
		g.Events, g.Held, g.Waiting, g.Document, g.Synced = nil, nil, nil, "", time.Time{}
		return gt.PutGroup(*g)
	})
}

// ReceiveForTest is receive: events as a member passes them on.
func (e *Engine) ReceiveForTest(ctx context.Context, id string, events []wire.Envelope) error {
	_, err := e.receive(ctx, id, events, nil, "", "")
	return err
}

// ReceiveWithStateForTest is receive with the state document a
// group-sync answer carried.
func (e *Engine) ReceiveWithStateForTest(ctx context.Context, id string, events []wire.Envelope, state []byte) error {
	_, err := e.receive(ctx, id, events, nil, wire.Encode64(state), "")
	return err
}

// ReceiveMailForTest is receive with mail, as a member passes it on.
func (e *Engine) ReceiveMailForTest(ctx context.Context, id string, mail []wire.Envelope) error {
	_, err := e.receive(ctx, id, nil, mail, "", "")
	return err
}

// GroupRecordForTest is a group's record as stored.
func (e *Engine) GroupRecordForTest(ctx context.Context, id string) (*GroupRecord, error) {
	var out *GroupRecord
	err := e.cfg.Store.Read(ctx, func(tx Tx) error {
		g, err := tx.(GroupsTx).Group(id)
		out = g
		return err
	})
	return out, err
}

// GroupMemberKeyForTest is the lookup group-pair's admission makes.
func (e *Engine) GroupMemberKeyForTest(ctx context.Context, key []byte) bool {
	return e.memberKey(ctx, wire.Encode64(key))
}

// SignGroupEventForTest signs an event of this server's in a group as
// given (its seq and date untouched, nothing checked): for tests of what
// a copy keeps from a member that floods it.
func (e *Engine) SignGroupEventForTest(id string, ev wire.Event) wire.Envelope {
	ev.Group, ev.Signer, ev.Member = id, wire.Encode64(e.current().Public()), wire.Encode64(e.current().Public())
	env, _, _ := wire.SignEvent(e.current(), ev)
	return env
}

// GroupMailForTest is the mail a group's copy keeps.
func (e *Engine) GroupMailForTest(ctx context.Context, id string) []wire.Envelope {
	g, _ := e.GroupRecordForTest(ctx, id)
	var out []wire.Envelope
	if g != nil {
		for _, m := range g.Mail {
			out = append(out, wire.Envelope{Mail: m.Mail, Signature: m.Signature})
		}
	}
	return out
}

// DropGroupMailForTest drops the mail a group's copy keeps, as if pushed
// out by others'.
func (e *Engine) DropGroupMailForTest(ctx context.Context, id string) error {
	return e.updateGroup(ctx, id, func(g *GroupRecord) { g.Mail = nil })
}

// BlockedForTest says whether a key is recorded blocked.
func (e *Engine) BlockedForTest(ctx context.Context, key []byte) bool {
	blocked := false
	_ = e.cfg.Store.Read(ctx, func(tx Tx) error {
		f, err := tx.Forgotten(sha256Of(key))
		blocked = f != nil && f.Blocked
		return err
	})
	return blocked
}

// ComputesForTest counts the group states computed (not taken from what
// was kept).
func ComputesForTest() int64 { return computes.Load() }

// SendMailForTest seals and sends a group mail as the engine does, with
// any kind and answers: for tests of what a receiver does with mail it
// never asked for.
func (e *Engine) SendMailForTest(ctx context.Context, id, to, kind, answers string) error {
	return e.sendMail(ctx, id, to, kind, answers)
}

// PublicKeyForTest is this server's current key.
func (e *Engine) PublicKeyForTest() []byte { return e.current().Public() }

// SetRelayBoundsForTest sets the relay's segment cap and media idle
// limit, and gives what puts them back.
func SetRelayBoundsForTest(segment int64, idle time.Duration) func() {
	oldSegment, oldIdle := segmentCap, mediaIdle
	segmentCap, mediaIdle = segment, idle
	return func() { segmentCap, mediaIdle = oldSegment, oldIdle }
}

// SetCheckpointAboveForTest sets how many events above the line make the
// owner sign a checkpoint, until the function it gives is called.
func SetCheckpointAboveForTest(n int) func() {
	old := checkpointAbove
	checkpointAbove = n
	return func() { checkpointAbove = old }
}

// SetSyncPageForTest sets how many events a group-sync answer carries at
// most, until the function it gives is called.
func SetSyncPageForTest(n int) func() {
	old := syncPage
	syncPage = n
	return func() { syncPage = old }
}

// SyncWithForTest runs group-sync for a group with peer id, page after
// page, as the engine's rounds do.
func (e *Engine) SyncWithForTest(ctx context.Context, group, id string) error {
	p, err := e.peerRecord(ctx, id)
	if err != nil {
		return err
	}
	return e.syncWith(ctx, group, p)
}

// LateJoinedForTest has a newcomer's next steps come late: none run
// (profileMade false), or its profile made but not pushed yet.
func (e *Engine) LateJoinedForTest(profileMade bool) {
	e.lateJoined.Store(map[bool]int32{false: 1, true: 2}[profileMade])
}
