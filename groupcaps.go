package msfp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/msfp-io/msfp-go/wire"
)

// What a copy of a group keeps at most (MSFP groups sections 3.2 and 5),
// so that no member makes every copy grow without bound, and the state
// each group's events give, kept while they are the same.

// The caps on the events kept (groups section 3.2).
const (
	maxMemberEventsPerDay   = 100
	maxMemberProfilesPerDay = 10
	maxMemberEvents         = 10_000
	maxMemberPending        = 100
	maxGroupPending         = 1_000
	maxGroupEvents          = 100_000
	// maxMailMarks caps the handled and used mail remembered, each.
	maxMailMarks = 1_000
)

// groupStates keeps, per group, the state its events last gave, keyed by
// those events, and the current keys of its members: whether a key is a
// member's is a lookup (groups section 8), never a replay.
type groupStates struct {
	mu    sync.Mutex
	built bool // every stored group's state was computed once
	by    map[string]*groupComputed
}

type groupComputed struct {
	key     [32]byte
	state   *wire.GroupState
	results map[string]wire.EventResult
	keys    map[string]bool // the members' current keys
}

// computes counts the states computed, for the tests.
var computes atomic.Int64

// eventsKey identifies a set of envelopes, whatever their order.
func eventsKey(envs []wire.Envelope) [32]byte {
	sums := make([][32]byte, len(envs))
	for i, e := range envs {
		sums[i] = sha256.Sum256([]byte(e.Payload + "." + e.Signature))
	}
	slices.SortFunc(sums, func(a, b [32]byte) int { return strings.Compare(string(a[:]), string(b[:])) })
	h := sha256.New()
	for _, s := range sums {
		h.Write(s[:])
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// compute is wire.ComputeGroup for a group's envelopes, kept while they
// are the same. The state it gives is a copy the caller may replace
// (sign does); its maps and results are shared, and only read.
func (e *Engine) compute(id string, envs []wire.Envelope, doc []byte, frozen int64) (*wire.GroupState, map[string]wire.EventResult) {
	key := eventsKey(envs)
	if doc != nil {
		key = sha256.Sum256(append(key[:], doc...))
	}
	if frozen > 0 {
		key = sha256.Sum256(append(key[:], strconv.FormatInt(frozen, 10)...))
	}
	e.groupStates.mu.Lock()
	c := e.groupStates.by[id]
	e.groupStates.mu.Unlock()
	if c == nil || c.key != key {
		computes.Add(1)
		s, results := wire.ComputeGroupFrozen(id, envs, doc, frozen)
		c = &groupComputed{key: key, state: s, results: results, keys: map[string]bool{}}
		for _, m := range s.Members {
			c.keys[m.Key] = true
		}
		e.groupStates.mu.Lock()
		if e.groupStates.by == nil {
			e.groupStates.by = map[string]*groupComputed{}
		}
		e.groupStates.by[id] = c
		e.groupStates.mu.Unlock()
	}
	st := *c.state
	return &st, c.results
}

// forgetState drops what was kept of a group's state: it is no longer
// this server's.
func (e *Engine) forgetState(id string) {
	e.groupStates.mu.Lock()
	delete(e.groupStates.by, id)
	e.groupStates.mu.Unlock()
}

// memberKey says whether key is the current key of a member of one of
// this server's groups, as their states last computed say. The first
// call computes every stored group's state once.
func (e *Engine) memberKey(ctx context.Context, key string) bool {
	e.groupStates.mu.Lock()
	built := e.groupStates.built
	e.groupStates.mu.Unlock()
	if !built {
		_ = e.cfg.Store.Read(ctx, func(tx Tx) error {
			gt, err := groupsTx(tx)
			if err != nil {
				return nil
			}
			gs, err := gt.Groups()
			for i := range gs {
				e.stateOf(&gs[i])
			}
			return err
		})
		e.groupStates.mu.Lock()
		e.groupStates.built = true
		e.groupStates.mu.Unlock()
	}
	e.groupStates.mu.Lock()
	defer e.groupStates.mu.Unlock()
	for _, c := range e.groupStates.by {
		if c.keys[key] {
			return true
		}
	}
	return false
}

// eventHead is what the caps read of an event.
type eventHead struct {
	member, typ string
	seq, date   int64
}

func headOf(ev StoredEvent) eventHead {
	b, _ := wire.Decode64(ev.Event, -1)
	var h struct {
		Member string `json:"member"`
		Type   string `json:"type"`
		Seq    int64  `json:"seq"`
		Date   int64  `json:"date"`
	}
	_ = wire.DecodeEntry(b, &h)
	return eventHead{h.Member, h.Type, h.Seq, h.Date}
}

// eventCounts counts a group's kept events for the caps of groups section
// 3.2.
type eventCounts struct {
	all      int            // above the line, the owner events left out
	day      map[string]int // member + day
	profiles map[string]int // member + day
	s        *wire.GroupState
}

func newEventCounts(kept []StoredEvent, s *wire.GroupState) *eventCounts {
	c := &eventCounts{day: map[string]int{}, profiles: map[string]int{}, s: s}
	for _, ev := range kept {
		c.add(headOf(ev))
	}
	return c
}

func dayOf(h eventHead) string {
	return h.member + " " + time.Unix(h.date, 0).UTC().Format(time.DateOnly)
}

func (c *eventCounts) owners(h eventHead) bool {
	return h.member == c.s.Owner && wire.IsOwnerEvent(h.typ)
}

func (c *eventCounts) add(h eventHead) {
	if h.seq > c.s.Line(h.member) && !c.owners(h) {
		c.all++
	}
	if h.typ != wire.EventCheckpoint && h.typ != wire.EventLeft {
		c.day[dayOf(h)]++
		if h.typ == wire.EventProfile {
			c.profiles[dayOf(h)]++
		}
	}
}

// room says whether one more event fits the caps: a member's seq at most
// 10,000 above its line; the group's events above the line, owner events
// left out; and of a member's day, one more than it may sign, which keeps
// the proof of its overflow (groups section 3.2). Checkpoints, and a
// member's lowest left not replayed (exempt), count toward no cap.
func (c *eventCounts) room(h eventHead, exempt bool) bool {
	if h.typ == wire.EventCheckpoint || exempt {
		return true
	}
	return h.seq-c.s.Line(h.member) <= maxMemberEvents && (c.all < maxGroupEvents || c.owners(h)) &&
		(h.typ == wire.EventLeft || c.day[dayOf(h)] <= maxMemberEventsPerDay &&
			(h.typ != wire.EventProfile || c.profiles[dayOf(h)] <= maxMemberProfilesPerDay))
}

// byMemberSeq orders events by member ID, then seq: the order the caps
// take a batch in, and group-sync's answer (groups sections 3.2 and 8.1).
func byMemberSeq(a, b eventHead) int {
	if c := strings.Compare(a.member, b.member); c != 0 {
		return c
	}
	return cmp.Compare(a.seq, b.seq)
}

// ---- mail (groups section 5) -------------------------------------------------------

// mailHead is who a stored mail is from and to.
func mailHead(sm StoredMail) (from, to string) {
	b, _ := wire.Decode64(sm.Mail, -1)
	var h struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	_ = wire.DecodeEntry(b, &h)
	return h.From, h.To
}

// mailSenders counts the mail kept per sender.
func mailSenders(mail []StoredMail) map[string]int {
	out := map[string]int{}
	for _, m := range mail {
		from, _ := mailHead(m)
		out[from]++
	}
	return out
}

// maxMailFrom is how many mails one sender may have kept: twice the
// group's members (groups section 5).
func maxMailFrom(s *wire.GroupState) int { return 2 * len(s.Members) }

// tidyMail drops the mail no longer carried: expired, or from or to a
// server no longer a member; then, past 1,000, the soonest to expire of
// the sender that has the most, so that no sender pushes the others' out.
// It forgets what was sent, handled or used once expired (groups
// sections 5 and 8.3).
func tidyMail(g *GroupRecord, s *wire.GroupState, now time.Time) {
	g.Mail = slices.DeleteFunc(g.Mail, func(m StoredMail) bool {
		from, to := mailHead(m)
		return m.Expires < now.Unix() || s.Members[from] == nil || s.Members[to] == nil
	})
	if len(g.Mail) > maxKeptMail {
		senders := mailSenders(g.Mail)
		slices.SortStableFunc(g.Mail, func(a, b StoredMail) int { return cmp.Compare(a.Expires, b.Expires) })
		for len(g.Mail) > maxKeptMail {
			top, most := "", 0
			for from, n := range senders {
				if n > most || n == most && from < top {
					top, most = from, n
				}
			}
			i := slices.IndexFunc(g.Mail, func(m StoredMail) bool { from, _ := mailHead(m); return from == top })
			g.Mail = slices.Delete(g.Mail, i, i+1)
			senders[top]--
		}
	}
	g.Sent = slices.DeleteFunc(g.Sent, func(x SentMail) bool { return !x.Expires.After(now) })
	// What a former version remembered as used, without its expiry: kept
	// for as long as a mail lives.
	for _, id := range g.Used {
		g.Spent = append(g.Spent, MailMark{ID: id, Expires: now.Add(wire.MailLifetime).Unix()})
	}
	g.Used = nil
	g.Spent = tidyMarks(g.Spent, now)
	g.Handled = tidyMarks(g.Handled, now)
}

// tidyMarks drops the marks expired, then the soonest to expire past
// maxMailMarks.
func tidyMarks(marks []MailMark, now time.Time) []MailMark {
	marks = slices.DeleteFunc(marks, func(m MailMark) bool { return m.Expires < now.Unix() })
	if len(marks) > maxMailMarks {
		slices.SortStableFunc(marks, func(a, b MailMark) int { return cmp.Compare(b.Expires, a.Expires) })
		marks = marks[:maxMailMarks]
	}
	return marks
}

func hasMark(marks []MailMark, id string) bool {
	return slices.ContainsFunc(marks, func(m MailMark) bool { return m.ID == id })
}
