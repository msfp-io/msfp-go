package msfp

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/msfp-io/msfp-go/wire"
)

// Checkpoints (MSFP groups section 3.7): the owner's server sums its list
// up once it keeps more than 50,000 events above the line.

// checkpointAbove is how many events above the line make the owner's
// server sign a checkpoint; a variable for the tests.
var checkpointAbove = 50_000

const (
	// checkpointLeaves is what a checkpoint leaves out of each member's
	// events, so that those still on their way have time to arrive.
	checkpointLeaves = 30 * 24 * time.Hour
	// checkpointMembers is how many members one checkpoint raises at most:
	// an event is at most 4,096 bytes.
	checkpointMembers = 50
)

// lowestLefts are, per member, the ID of its left with the lowest seq
// among those not replayed: it counts toward no cap, and waits for its
// joined as long as it takes (groups section 3.2).
func lowestLefts(results map[string]wire.EventResult) map[string]string {
	out := map[string]string{}
	for id, r := range results {
		if r.Event.Type != wire.EventLeft || r.Verdict != wire.Pending {
			continue
		}
		cur, ok := out[r.Event.Member]
		if !ok || r.Event.Seq < results[cur].Event.Seq || r.Event.Seq == results[cur].Event.Seq && id < cur {
			out[r.Event.Member] = id
		}
	}
	return out
}

// aboveLine counts a group's events kept above the line.
func (e *Engine) aboveLine(g *GroupRecord) int {
	_, results := e.compute(g.ID, envelopes(g.Events, g.Held), docOf(g), frozenOf(g))
	n := 0
	for _, r := range results {
		if r.Verdict != wire.Retired && r.Verdict != wire.Forged {
			n++
		}
	}
	return n
}

// checkpointMarks are the watermarks of this server's next checkpoint,
// the members in the order they are raised: the owner first, with all
// its events (its checkpoint takes the next ownerSeq, so its document has
// every owner event before it), then the members with the most events
// above their line. A member's watermark is its last seq before a gap,
// an event not replayed, two at one seq, or one dated within the last 30
// days. None when the owner's events aren't all replayed.
func checkpointMarks(s *wire.GroupState, results map[string]wire.EventResult, now time.Time) ([]string, map[string]int64) {
	bySeq := map[string]map[int64][]wire.EventResult{}
	for _, r := range results {
		if r.Verdict == wire.Forged || r.Verdict == wire.Retired {
			continue
		}
		m := r.Event.Member
		if bySeq[m] == nil {
			bySeq[m] = map[int64][]wire.EventResult{}
		}
		bySeq[m][r.Event.Seq] = append(bySeq[m][r.Event.Seq], r)
	}
	cutoff := now.Add(-checkpointLeaves).Unix()
	marks := map[string]int64{}
	for m, seqs := range bySeq {
		w := s.Line(m)
		for {
			l := seqs[w+1]
			if len(l) != 1 || l[0].Verdict != wire.Counted && l[0].Verdict != wire.Refused || m != s.Owner && l[0].Event.Date > cutoff {
				break
			}
			w++
		}
		if w > s.Line(m) {
			marks[m] = w
		}
	}
	if s.Highest(s.Owner) > max(marks[s.Owner], s.Line(s.Owner)) {
		return nil, nil
	}
	order := make([]string, 0, len(marks))
	for m := range marks {
		order = append(order, m)
	}
	slices.SortFunc(order, func(a, b string) int {
		return cmp.Or(cmp.Compare(b2i(b == s.Owner), b2i(a == s.Owner)),
			cmp.Compare(marks[b]-s.Line(b), marks[a]-s.Line(a)), strings.Compare(a, b))
	})
	if len(order) > checkpointMembers {
		order = order[:checkpointMembers]
	}
	return order, marks
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// checkpoint signs this server's checkpoint of a group it owns, keeps it
// with its state document, drops what it retires, and passes it on: the
// members ask for the document with group-sync (groups section 3.7).
func (e *Engine) checkpoint(ctx context.Context, id string) error {
	if _, busy := e.checkpointing.LoadOrStore(id, true); busy {
		return nil
	}
	defer e.checkpointing.Delete(id)
	to := e.groupPeers(ctx, id, "")
	var sent StoredEvent
	err := e.cfg.Store.Update(ctx, func(tx Tx) error {
		sent = StoredEvent{}
		gt, err := groupsTx(tx)
		if err != nil {
			return err
		}
		g, err := gt.Group(id)
		if err != nil || g == nil {
			return cmpErr(err, ErrNotFound)
		}
		doc := docOf(g)
		envs := envelopes(g.Events, g.Held)
		s, results := e.compute(id, envs, doc, frozenOf(g))
		if s.Owner != g.Me {
			return ErrNoRight
		}
		order, marks := checkpointMarks(s, results, e.now())
		if len(order) == 0 {
			return nil
		}
		for n := len(order); n > 0; n -= 10 {
			wm := map[string]int64{}
			for _, m := range order[:n] {
				wm[m] = marks[m]
			}
			state, covered, err := wire.CheckpointDocument(id, envs, doc, wm, s.OwnerSeq+1)
			if err != nil {
				return err
			}
			ev := wire.Event{Group: id, Type: wire.EventCheckpoint, Signer: wire.Encode64(e.current().Public()), Member: g.Me,
				Seq: s.Highest(g.Me) + 1, Date: max(e.now().Unix(), s.LastDate(g.Me)), OwnerSeq: s.OwnerSeq + 1,
				Watermarks: wm, State: wire.StateHash(state), Covered: covered, From: s.SelectedCheckpoint()}
			env, eid, err := wire.SignEvent(e.current(), ev)
			if err != nil {
				continue // over 4,096 bytes: fewer members
			}
			next, res := e.compute(id, append(slices.Clone(envs), env), state, frozenOf(g))
			if r := res[eid]; r.Verdict != wire.Counted || next.SelectedCheckpoint() != eid {
				return ErrNoRight.with(errors.New("the checkpoint doesn't count: " + r.Reason))
			}
			sent = StoredEvent{Event: env.Payload, Signature: env.Signature, Received: e.now()}
			g.Events = append(g.Events, sent)
			g.Document = wire.Encode64(state)
			keepStanding(g, res)
			if err := gt.PutGroup(*g); err != nil {
				return err
			}
			return e.afterEvents(tx, g, next, nil)
		}
		return errors.New("msfp: no checkpoint fits in an event")
	})
	if err == nil && sent.Event != "" {
		e.pushTo(to, id, []StoredEvent{sent}, nil)
	}
	return err
}
