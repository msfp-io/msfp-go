package msfp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/msfp-io/msfp-go"
	"github.com/msfp-io/msfp-go/wire"
)

// A member flooding its copy's neighbours: what they keep is capped
// (MSFP groups section 3.2): 100 events of one member a day, 10 of them
// profiles, and one more as the proof of its overflow; 100 not ready per
// member. The state is computed once while
// the events are the same.
func TestGroupEventCaps(t *testing.T) {
	ctx := context.Background()
	clk := newClock(1800000000)
	a := newServer(t, msfp.Config{Name: func() string { return "A" }, Clock: clk})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	base := a.eng.GroupEnvelopesForTest(ctx, g.ID) // founded, A's profile
	now := clk.Now().Unix()
	flood := func(from, n int64, typ string) []wire.Envelope {
		var out []wire.Envelope
		for i := range n {
			out = append(out, a.eng.SignGroupEventForTest(g.ID, wire.Event{Type: typ, Seq: from + i, Date: now, Name: "A"}))
		}
		return out
	}
	kept := func(c *server) int { return len(c.eng.GroupEnvelopesForTest(ctx, g.ID)) }
	copyOf := func(name string) *server {
		c := newServer(t, msfp.Config{Name: func() string { return name }, Clock: clk})
		if err := c.eng.SeedGroupForTest(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
		if err := c.eng.ReceiveForTest(ctx, g.ID, base); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// 150 events of a type of a later version, one day: 101 kept, the
	// two A had included: 100 and the proof of A's overflow.
	c := copyOf("C")
	if err := c.eng.ReceiveForTest(ctx, g.ID, flood(3, 150, "x-note")); err != nil {
		t.Fatal(err)
	}
	if n := kept(c); n != 101 {
		t.Errorf("events of one member in a day: %d kept, want 101", n)
	}
	// 20 profiles in a day: 11 kept (A's first included), the rest not.
	d := copyOf("D")
	if err := d.eng.ReceiveForTest(ctx, g.ID, flood(3, 20, wire.EventProfile)); err != nil {
		t.Fatal(err)
	}
	if n := kept(d); n != 12 {
		t.Errorf("profiles of one member in a day: %d events kept, want 12 (founded and 11 profiles)", n)
	}
	// 150 events that wait for a seq never sent: 100 kept.
	f := copyOf("F")
	clk.Add(24 * time.Hour)
	now = clk.Now().Unix()
	if err := f.eng.ReceiveForTest(ctx, g.ID, flood(1000, 150, "x-note")); err != nil {
		t.Fatal(err)
	}
	if n := kept(f); n != 2+100 {
		t.Errorf("events not ready of one member: %d kept, want 102", n)
	}
	// Reading the group again and again computes nothing new.
	before := msfp.ComputesForTest()
	for range 5 {
		if _, err := f.eng.Group(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n := msfp.ComputesForTest() - before; n != 0 {
		t.Errorf("the state computed %d times for the same events", n)
	}
}

// group-pair's admission is a lookup in the members' keys, never a replay
// (MSFP groups section 8): a stranger's request costs no state computed.
func TestGroupPairAdmissionLookup(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	_ = n
	ga, _ := a.eng.Group(ctx, g.ID)
	bKey, _ := wire.Decode64(memberNamed(ga, "B"), 32)
	if !a.eng.GroupMemberKeyForTest(ctx, bKey) {
		t.Fatal("B isn't found a member")
	}
	before := msfp.ComputesForTest()
	for range 20 {
		if a.eng.GroupMemberKeyForTest(ctx, wire.NewKey().Public()) {
			t.Fatal("a stranger found a member")
		}
	}
	if n := msfp.ComputesForTest() - before; n != 0 {
		t.Errorf("strangers' lookups computed %d states", n)
	}
	_ = b
}

// Mail is capped per sender: twice the members (MSFP groups section 5).
// A mail to this server it handled isn't kept again if it comes back after
// being pushed out; a request past its expiry can't be answered.
func TestGroupMailCaps(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	gb, _ := b.eng.Group(ctx, g.ID)
	nID := memberNamed(gb, "N")
	for range 20 {
		if err := b.eng.SendMailForTest(ctx, g.ID, nID, "request", ""); err != nil {
			t.Fatal(err)
		}
	}
	settle(a, b, n)
	fromB := 0
	for _, m := range a.eng.GroupMailForTest(ctx, g.ID) {
		raw, _ := wire.Decode64(m.Mail, -1)
		var head struct {
			From string `json:"from"`
		}
		_ = json.Unmarshal(raw, &head)
		if head.From == memberNamed(gb, "B") {
			fromB++
		}
	}
	if fromB > 6 {
		t.Errorf("A carries %d mails from B, a group of 3: at most 6", fromB)
	}
	// N's request to B, handled: refused by B's operator, then pushed out
	// of B's copy, it comes back: not kept, nor asked again.
	gb, _ = b.eng.Group(ctx, g.ID)
	var request string
	for _, r := range gb.Requests {
		if r.From == nID {
			request = r.Mail
		}
	}
	if request == "" {
		t.Fatalf("B's requests: %+v", gb.Requests)
	}
	mail := n.eng.GroupMailForTest(ctx, g.ID)
	if err := b.eng.RefuseRequest(ctx, g.ID, request); err != nil {
		t.Fatal(err)
	}
	if err := b.eng.LiftRefusal(ctx, g.ID, nID); err != nil {
		t.Fatal(err)
	}
	if err := b.eng.DropGroupMailForTest(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.eng.ReceiveMailForTest(ctx, g.ID, mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if gb, _ = b.eng.Group(ctx, g.ID); slices.ContainsFunc(gb.Requests, func(r msfp.GroupRequestView) bool { return r.Mail == request }) {
		t.Error("a request handled came back, and waits for the operator again")
	}
}

// A request answered after it expired: its sender refuses the group-pair
// (MSFP groups section 8.3), and the two aren't linked.
func TestGroupRequestExpired(t *testing.T) {
	ctx := context.Background()
	clk := newClock(time.Now().Unix())
	a, b, n, g := trio(t, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.GroupSettingsDefault)
	gb, _ := b.eng.Group(ctx, g.ID)
	if len(gb.Requests) != 1 {
		t.Fatalf("B's requests: %+v", gb.Requests)
	}
	clk.Add(wire.MailLifetime + time.Hour)
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err == nil {
		t.Error("an expired request answered")
	}
	settle(a, b, n)
	if p := peerNamed(t, n, "B"); p.State == msfp.Paired {
		t.Errorf("N paired with B on an expired request: %+v", p)
	}
}

// A member's clock set back: its next event is dated no earlier than its
// last, and counts (MSFP groups section 3.5, dates follow seqs).
func TestGroupClockBack(t *testing.T) {
	ctx := context.Background()
	clk := newClock(1800000000)
	a := newServer(t, msfp.Config{Name: func() string { return "A" }, Clock: clk})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(-48 * time.Hour)
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family, later", msfp.GroupSettingsDefault); err != nil {
		t.Fatalf("settings with the clock set back: %v", err)
	}
	if v, _ := a.eng.Group(ctx, g.ID); v.Name != "Family, later" {
		t.Errorf("name %q", v.Name)
	}
}

// A group code stops working when its maker loses the right to invite
// (MSFP groups section 2): checked when it is used.
func TestGroupCodeAfterRoleLost(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	ga, _ := a.eng.Group(ctx, g.ID)
	bID := memberNamed(ga, "B")
	if err := a.eng.SetAdmin(ctx, g.ID, bID, true); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	code, _, err := b.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: g.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.eng.SetAdmin(ctx, g.ID, bID, false); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	c := newServer(t, msfp.Config{Name: func() string { return "C" }})
	if _, err := c.eng.RedeemCode(ctx, code); err == nil {
		t.Error("a code redeemed after its maker lost the right to invite")
	}
	if p := peerNamed(t, b, "C"); p.ID != "" {
		t.Errorf("B holds C, waiting: %+v", p)
	}
}

// Redeeming a code doesn't lift a block: only the operator's acceptance
// does; a refusal leaves it (MSFP core section 7.4).
func TestBlockKeptUntilAccepted(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	x := newServer(t, msfp.Config{Name: func() string { return "X" }})
	_, onA := pair(t, x, a)
	_ = onA
	xOnA := peerNamed(t, a, "X")
	if err := a.eng.BlockPeer(ctx, xOnA.ID); err != nil {
		t.Fatal(err)
	}
	xKey := x.eng.PublicKeyForTest()
	if !a.eng.BlockedForTest(ctx, xKey) {
		t.Fatal("X isn't blocked")
	}
	redeem := func() msfp.PeerView {
		t.Helper()
		code, _, err := a.eng.MakeCodeWith(ctx, msfp.CodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := x.eng.RedeemCode(ctx, code); err != nil {
			t.Fatal(err)
		}
		waitAll(a, x)
		return peerNamed(t, a, "X")
	}
	waiting := redeem()
	if !a.eng.BlockedForTest(ctx, xKey) {
		t.Error("the block lifted by redeeming a code, before the operator's choice")
	}
	if err := a.eng.End(ctx, waiting.ID); err != nil {
		t.Fatal(err)
	}
	if !a.eng.BlockedForTest(ctx, xKey) {
		t.Error("the block lifted by refusing the server that used a code")
	}
	waiting = redeem()
	if _, err := a.eng.Accept(ctx, waiting.ID); err != nil {
		t.Fatal(err)
	}
	if a.eng.BlockedForTest(ctx, xKey) {
		t.Error("still blocked once the operator accepted")
	}
}

// A request from a member this server holds in a pairing not settled yet
// (waiting for an operator) is dropped: the pairing doesn't gain the group
// (MSFP groups section 4.1).
func TestGroupRequestFromUnsettled(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	gb, _ := b.eng.Group(ctx, g.ID)
	for _, r := range gb.Requests {
		_ = b.eng.RefuseRequest(ctx, g.ID, r.Mail)
		_ = b.eng.LiftRefusal(ctx, g.ID, r.From)
	}
	// B redeems a plain code of N's: N's operator hasn't answered.
	code, _, err := n.eng.MakeCodeWith(ctx, msfp.CodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.eng.RedeemCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	waitAll(b, n)
	if err := n.eng.DropGroupMailForTest(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	gn, _ := n.eng.Group(ctx, g.ID)
	if err := b.eng.RequestMember(ctx, g.ID, memberNamed(gn, "N")); err != nil && !errors.Is(err, msfp.ErrNotMember) {
		t.Logf("B's request: %v", err)
	}
	if err := n.eng.SendMailForTest(ctx, g.ID, memberNamed(gn, "B"), "request", ""); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if p := peerNamed(t, b, "N"); slices.Contains(p.Groups, g.ID) {
		t.Errorf("B's pairing with N, waiting for N's operator, gained the group: %+v", p)
	}
}

// group-sync's answer is sorted by member, then seq, before its cap
// (MSFP groups section 8.1).
func TestGroupSyncSorted(t *testing.T) {
	ctx := context.Background()
	_, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	_ = n
	onA := peerNamed(t, b, "A")
	var ans struct {
		Events []wire.Envelope `json:"events"`
	}
	if status, err := b.eng.CallForTest(ctx, onA.ID, "group-sync", map[string]any{"group": g.ID, "have": map[string]int64{}}, &ans); err != nil || status != http.StatusOK {
		t.Fatalf("group-sync: %d %v", status, err)
	}
	type head struct {
		Member string `json:"member"`
		Seq    int64  `json:"seq"`
	}
	var heads []head
	for _, e := range ans.Events {
		raw, _ := wire.Decode64(e.Payload, -1)
		var h head
		_ = json.Unmarshal(raw, &h)
		heads = append(heads, h)
	}
	if len(heads) < 5 || !slices.IsSortedFunc(heads, func(x, y head) int {
		if c := strings.Compare(x.Member, y.Member); c != 0 {
			return c
		}
		return int(x.Seq - y.Seq)
	}) {
		t.Errorf("group-sync's events: %+v", heads)
	}
}
