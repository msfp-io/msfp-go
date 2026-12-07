package msfp

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/msfp-io/msfp-go/wire"
)

// Wrong documents (MSFP groups sections 3.7, 6 and 8.5): a checkpoint
// whose state document the replay of its covered events doesn't give
// proves that the owner misbehaved. The copy that finds one keeps it whole
// (the two checkpoints, their documents and the covered events), names it
// in proofs, and the others fetch it with group-proof, check it, and
// freeze the owner too.

const callGroupProof = "group-proof"

// maxProofPages bounds a group-proof fetch: 500 events a page, a
// checkpoint covers far fewer than 500,000.
const maxProofPages = 1000

// WrongProof is a proof of a wrong document a copy holds: the checkpoint
// and its state document, the checkpoint its from names and that one's
// document (none: it started from founded), and the events it covers,
// sorted by member, seq, then ID.
type WrongProof struct {
	Checkpoint StoredEvent   `json:"checkpoint"`
	State      string        `json:"state"`
	From       *StoredEvent  `json:"from,omitempty"`
	FromState  string        `json:"fromState,omitempty"`
	Events     []StoredEvent `json:"events"`
	OwnerSeq   int64         `json:"ownerSeq"`
}

// frozenOf is the ownerSeq a group's owner is frozen from by the wrong
// document the copy holds; 0: none.
func frozenOf(g *GroupRecord) int64 {
	if g == nil || g.Wrong == nil {
		return 0
	}
	return g.Wrong.OwnerSeq
}

// proofIDs are the checkpoints a copy names in proofs.
func proofIDs(g *GroupRecord) []string {
	if g.Wrong == nil {
		return nil
	}
	return []string{storedID(g.Wrong.Checkpoint)}
}

func stored(env wire.Envelope) StoredEvent {
	return StoredEvent{Event: env.Payload, Signature: env.Signature}
}

func storedEnv(ev StoredEvent) wire.Envelope {
	return wire.Envelope{Payload: ev.Event, Signature: ev.Signature}
}

// findWrong checks the checkpoint a copy selects now, with its document
// doc, against the events it holds (pool) and the document it selected
// before (oldDoc): a proof when the copy holds every event it covers and
// the document it started from, and their replay doesn't give doc.
func findWrong(id string, pool []StoredEvent, oldDoc, doc []byte) *WrongProof {
	envs := envelopes(pool)
	cp, ok := wire.Selected(wire.Checkpoints(id, envs))
	if !ok || cp.State != wire.StateHash(doc) {
		return nil
	}
	byID := map[string]StoredEvent{}
	for _, ev := range pool {
		byID[storedID(ev)] = ev
	}
	floor := map[string]int64{}
	var from *StoredEvent
	var fromDoc []byte
	if cp.From != "" {
		f, ok := byID[cp.From]
		fc, isCP := wire.CheckpointOf(storedEnv(f))
		if !ok || !isCP || oldDoc == nil || fc.State != wire.StateHash(oldDoc) {
			return nil // the copy doesn't hold the document it started from
		}
		d, err := wire.ReadStateDocument(oldDoc)
		if err != nil {
			return nil
		}
		for _, m := range d.Members {
			floor[m.ID] = m.Seq
		}
		for m, w := range fc.Watermarks {
			floor[m] = max(floor[m], w)
		}
		from, fromDoc = &f, oldDoc
	}
	var covered []StoredEvent
	for _, ev := range pool {
		h := headOf(ev)
		if w, raised := cp.Watermarks[h.member]; raised && h.seq > floor[h.member] && h.seq <= w && storedID(ev) != cp.ID {
			covered = append(covered, ev)
		}
	}
	var fromEnv *wire.Envelope
	if from != nil {
		e := storedEnv(*from)
		fromEnv = &e
	}
	wrong, err := wire.WrongDocument(id, envs, storedEnv(byID[cp.ID]), doc, fromEnv, fromDoc, envelopes(covered))
	if err != nil || !wrong {
		return nil // not all of them, or not wrong
	}
	slices.SortFunc(covered, func(a, b StoredEvent) int {
		return cmp.Or(byMemberSeq(headOf(a), headOf(b)), strings.Compare(storedID(a), storedID(b)))
	})
	p := &WrongProof{Checkpoint: byID[cp.ID], State: wire.Encode64(doc), From: from, Events: covered, OwnerSeq: cp.OwnerSeq}
	if from != nil {
		p.FromState = wire.Encode64(fromDoc)
	}
	return p
}

// checkProof checks a proof fetched or found against a copy's events, and
// says whether it is one the copy keeps: wrong, and of a lower ownerSeq
// than the one it holds.
func checkProof(g *GroupRecord, p *WrongProof) bool {
	if g.Wrong != nil && p.OwnerSeq >= g.Wrong.OwnerSeq {
		return false
	}
	doc, ok1 := wire.Decode64(p.State, -1)
	var fromEnv *wire.Envelope
	var fromDoc []byte
	if p.From != nil {
		e := storedEnv(*p.From)
		fromEnv = &e
		b, ok := wire.Decode64(p.FromState, -1)
		if !ok {
			return false
		}
		fromDoc = b
	}
	cp, ok2 := wire.CheckpointOf(storedEnv(p.Checkpoint))
	if !ok1 || !ok2 || cp.OwnerSeq != p.OwnerSeq {
		return false
	}
	wrong, err := wire.WrongDocument(g.ID, envelopes(g.Events, g.Held), storedEnv(p.Checkpoint), doc, fromEnv, fromDoc, envelopes(p.Events))
	return err == nil && wrong
}

// announceProof names the copy's proof to its paired members but one
// (groups section 6).
func (e *Engine) announceProof(ctx context.Context, id, except string) {
	var ids []string
	_ = e.cfg.Store.Read(ctx, func(tx Tx) error {
		gt, err := groupsTx(tx)
		if err != nil {
			return err
		}
		g, err := gt.Group(id)
		if err == nil && g != nil {
			ids = proofIDs(g)
		}
		return err
	})
	if len(ids) == 0 {
		return
	}
	body := groupPushRequest{Group: id, Proofs: ids}
	for _, p := range e.groupPeers(ctx, id, except) {
		if p.Inbound != InboundYes {
			continue
		}
		var none struct{}
		if _, err := e.call(ctx, &p, callGroupPush, body, &none, true); err != nil {
			e.log.Debug("msfp: naming a proof failed", "peer", p.ID, "error", err)
		}
	}
}

// fetchProofs fetches, with group-proof, the proofs a member named that
// this copy lacks, keeps the first that holds, and names it in turn.
func (e *Engine) fetchProofs(ctx context.Context, id string, p *PeerRecord, named []string) {
	for _, cp := range named {
		var held []string
		var known *StoredEvent
		var frozen int64
		_ = e.cfg.Store.Read(ctx, func(tx Tx) error {
			gt, err := groupsTx(tx)
			if err != nil {
				return err
			}
			g, err := gt.Group(id)
			if err != nil || g == nil {
				return err
			}
			held, frozen = proofIDs(g), frozenOf(g)
			for _, ev := range append(slices.Clone(g.Events), g.Held...) {
				if storedID(ev) == cp {
					known = &ev
				}
			}
			return nil
		})
		if slices.Contains(held, cp) {
			continue
		}
		if c, ok := wire.CheckpointOf(storedEnvOr(known)); ok && frozen > 0 && c.OwnerSeq >= frozen {
			continue // the owner is frozen from as early already
		}
		proof, err := e.fetchProof(ctx, id, p, cp)
		if err != nil {
			e.log.Debug("msfp: fetching a proof failed", "group", id, "peer", p.ID, "error", err)
			continue
		}
		kept := false
		_ = e.updateGroup(ctx, id, func(g *GroupRecord) {
			if checkProof(g, proof) {
				g.Wrong, kept = proof, true
			}
		})
		if kept {
			e.announceProof(ctx, id, p.ID)
		}
	}
}

func storedEnvOr(ev *StoredEvent) wire.Envelope {
	if ev == nil {
		return wire.Envelope{}
	}
	return storedEnv(*ev)
}

// fetchProof reads a proof by pages with group-proof (groups section 8.5).
func (e *Engine) fetchProof(ctx context.Context, id string, p *PeerRecord, cp string) (*WrongProof, error) {
	req := groupProofRequest{Group: id, Checkpoint: cp}
	var proof *WrongProof
	for range maxProofPages {
		var ans groupProofAnswer
		r, err := e.call(ctx, p, callGroupProof, req, &ans, true)
		if err != nil {
			return nil, err
		}
		if r.status != http.StatusOK {
			return nil, ErrUnreachable.with(errors.New(r.problem))
		}
		if req.After == "" {
			if len(ans.Checkpoints) == 0 || len(ans.Checkpoints) > 2 || ans.State == "" {
				return nil, errors.New("msfp: a group-proof answer without its checkpoint")
			}
			c, ok := wire.CheckpointOf(ans.Checkpoints[0])
			if !ok {
				return nil, errors.New("msfp: a group-proof answer without its checkpoint")
			}
			proof = &WrongProof{Checkpoint: stored(ans.Checkpoints[0]), State: ans.State, OwnerSeq: c.OwnerSeq}
			if len(ans.Checkpoints) == 2 {
				f := stored(ans.Checkpoints[1])
				proof.From, proof.FromState = &f, ans.From
			}
		}
		for _, env := range ans.Events {
			proof.Events = append(proof.Events, stored(env))
		}
		if !ans.More || ans.Next == "" {
			return proof, nil
		}
		req.After = ans.Next
	}
	return nil, errors.New("msfp: a proof of too many pages")
}

type groupProofRequest struct {
	Group      string `json:"group"`
	Checkpoint string `json:"checkpoint"`
	After      string `json:"after,omitempty"`
}

type groupProofAnswer struct {
	Checkpoints []wire.Envelope `json:"checkpoints,omitempty"`
	State       string          `json:"state,omitempty"`
	From        string          `json:"from,omitempty"`
	Events      []wire.Envelope `json:"events"`
	More        bool            `json:"more"`
	Next        string          `json:"next,omitempty"`
}

// groupProof is group-proof, served: the proof this copy holds, the
// checkpoints and documents first, then the covered events by pages. Its
// cursor is the place of the next event, with the checkpoint's ID.
func (e *Engine) groupProof(req *request) response {
	var body groupProofRequest
	if wire.DecodeJSON(req.body, &body) != nil {
		return refuse(probInvalid)
	}
	g, ok := e.coMember(req, body.Group)
	if !ok || !e.on(req.peer, wire.PartGroups) || g.Wrong == nil || storedID(g.Wrong.Checkpoint) != body.Checkpoint {
		return refuse(probNotFound)
	}
	p := g.Wrong
	start := 0
	if n, err := strconv.Atoi(stripCursor(body.After, body.Checkpoint)); err == nil && n > 0 && n <= len(p.Events) {
		start = n
	}
	ans := groupProofAnswer{Events: []wire.Envelope{}}
	if start == 0 {
		ans.Checkpoints = []wire.Envelope{storedEnv(p.Checkpoint)}
		ans.State = p.State
		if p.From != nil {
			ans.Checkpoints = append(ans.Checkpoints, storedEnv(*p.From))
			ans.From = p.FromState
		}
	}
	end := min(start+syncPage, len(p.Events))
	for _, ev := range p.Events[start:end] {
		ans.Events = append(ans.Events, storedEnv(ev))
	}
	if end < len(p.Events) {
		ans.More, ans.Next = true, strconv.Itoa(end)+"."+body.Checkpoint
	}
	return answer(ans)
}

// stripCursor is a group-proof cursor's place, when it is of that
// checkpoint; "" otherwise.
func stripCursor(c, cp string) string {
	n, rest, ok := bytes.Cut([]byte(c), []byte("."))
	if !ok || string(rest) != cp {
		return ""
	}
	return string(n)
}
