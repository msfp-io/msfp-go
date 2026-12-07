package msfp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/msfp-io/msfp-go"
	"github.com/msfp-io/msfp-go/wire"
)

// A member over its day's cap: the copy keeps one event more, the proof,
// and the member is out of the group, whatever order the events came in
// (MSFP groups section 3.2).
func TestGroupOverflow(t *testing.T) {
	ctx := context.Background()
	clk := newClock(1800000000)
	a, b, n, g := trio(t, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.GroupSettingsDefault)
	_ = a
	gb, _ := b.eng.Group(ctx, g.ID)
	bID := memberNamed(gb, "B")
	s, _ := wire.ComputeGroup(g.ID, b.eng.GroupEnvelopesForTest(ctx, g.ID))
	from := s.Highest(bID) + 1
	var flood []wire.Envelope
	for i := range int64(110) {
		flood = append(flood, b.eng.SignGroupEventForTest(g.ID, wire.Event{Type: "x-note", Seq: from + i, Date: clk.Now().Unix() + i}))
	}
	for _, order := range [][]wire.Envelope{flood, reversed(flood)} {
		c := newServer(t, msfp.Config{Name: func() string { return "C" }, Clock: clk})
		if err := c.eng.SeedGroupForTest(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
		if err := c.eng.ReceiveForTest(ctx, g.ID, a.eng.GroupEnvelopesForTest(ctx, g.ID)); err != nil {
			t.Fatal(err)
		}
		if err := c.eng.ReceiveForTest(ctx, g.ID, order); err != nil {
			t.Fatal(err)
		}
		envs := c.eng.GroupEnvelopesForTest(ctx, g.ID)
		if day, ok := wire.OverflowDay(g.ID, bID, envs); !ok {
			t.Errorf("no overflow proved by the %d events kept", len(envs))
		} else if want := clk.Now().Unix() - clk.Now().Unix()%86400; day != want {
			t.Errorf("overflow on %d, want %d", day, want)
		}
		st, _ := wire.ComputeGroup(g.ID, envs)
		if st.Members[bID] != nil || !slices.Contains(st.Excluded, bID) {
			t.Errorf("B still a member after its overflow: excluded %v", st.Excluded)
		}
	}
	_ = n
}

func reversed(l []wire.Envelope) []wire.Envelope {
	out := slices.Clone(l)
	slices.Reverse(out)
	return out
}

// The owner sums the list up in a checkpoint once it keeps too many events
// above the line: the members take it with its state document from
// group-sync, keep of what it retires only what a copy keeps, and the
// group goes on (MSFP groups
// section 3.7).
func TestGroupCheckpoint(t *testing.T) {
	ctx := context.Background()
	clk := newClock(time.Now().Unix())
	a, b, n, g := trio(t, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.GroupSettingsDefault)
	for i := range 20 {
		if err := a.eng.SetGroupSettings(ctx, g.ID, fmt.Sprintf("Family %d", i), msfp.GroupSettingsDefault); err != nil {
			t.Fatal(err)
		}
	}
	settle(a, b, n)
	clk.Add(31 * 24 * time.Hour)
	defer msfp.SetCheckpointAboveForTest(10)()
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family, summed up", msfp.GroupSettingsDefault); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	var docs []string
	for i, c := range []*server{a, b, n} {
		name := []string{"A", "B", "N"}[i]
		r, _ := c.eng.GroupRecordForTest(ctx, g.ID)
		if r.Document == "" {
			t.Fatalf("%s has no state document", name)
		}
		docs = append(docs, r.Document)
		doc, _ := wire.Decode64(r.Document, -1)
		s, results := wire.ComputeGroupFrom(g.ID, envelopesOf(r), doc)
		if s.SelectedCheckpoint() == "" || results[s.SelectedCheckpoint()].Verdict != wire.Counted {
			t.Errorf("%s: no checkpoint selected", name)
		}
		retired := 0
		for id, res := range results {
			if res.Verdict == wire.Retired {
				retired++
				if !res.Standing {
					t.Errorf("%s keeps %s, retired", name, id)
				}
			}
		}
		if retired < 20 {
			t.Errorf("%s: %d events retired", name, retired)
		}
		if r.Wrong != nil {
			t.Errorf("%s holds a wrong-document proof of an honest checkpoint", name)
		}
		if v, _ := c.eng.Group(ctx, g.ID); v.Name != "Family, summed up" || len(v.Members) != 3 {
			t.Errorf("%s: %q with %d members", name, v.Name, len(v.Members))
		}
	}
	if docs[0] != docs[1] || docs[0] != docs[2] {
		t.Error("the copies hold different state documents")
	}
	// After it: the owner's events count, and reach the members.
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family, after", msfp.GroupSettingsDefault); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	for i, c := range []*server{b, n} {
		if v, _ := c.eng.Group(ctx, g.ID); v.Name != "Family, after" {
			t.Errorf("%s: %q after the checkpoint", []string{"B", "N"}[i], v.Name)
		}
	}
	// A later checkpoint starts from the one selected before, which its
	// from names (A makes several here, in the background):
	// the copies replay its covered events from the first document, and
	// find nothing wrong.
	for i := range 20 {
		if err := a.eng.SetGroupSettings(ctx, g.ID, fmt.Sprintf("Family again %d", i), msfp.GroupSettingsDefault); err != nil {
			t.Fatal(err)
		}
	}
	settle(a, b, n)
	clk.Add(31 * 24 * time.Hour)
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family, summed up twice", msfp.GroupSettingsDefault); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	ra, _ := a.eng.GroupRecordForTest(ctx, g.ID)
	sel, _ := wire.Selected(wire.Checkpoints(g.ID, envelopesOf(ra)))
	if sel.From == "" || sel.From == sel.ID {
		t.Fatalf("the selected checkpoint's from is %q", sel.From)
	}
	for i, c := range []*server{a, b, n} {
		r, _ := c.eng.GroupRecordForTest(ctx, g.ID)
		if r.Wrong != nil {
			t.Errorf("%s holds a wrong-document proof of the second checkpoint", []string{"A", "B", "N"}[i])
		}
		if v, _ := c.eng.Group(ctx, g.ID); v.Name != "Family, summed up twice" {
			t.Errorf("%s: %q after the second checkpoint", []string{"A", "B", "N"}[i], v.Name)
		}
	}
	// A newcomer's copy, from nothing: group-sync gives it the checkpoint
	// and its document, and the same state.
	c := newServer(t, msfp.Config{Name: func() string { return "C" }, Clock: clk})
	joinGroup(t, a, c, g.ID)
	settle(a, b, n, c)
	if v, _ := c.eng.Group(ctx, g.ID); v.Name != "Family, summed up twice" || len(v.Members) != 4 {
		t.Errorf("C: %q with %d members", v.Name, len(v.Members))
	}
}

// A recent ban of the owner's doesn't hold its checkpoint up (MSFP groups
// section 3.7, decision 18): its target is raised up to the ban's lastSeq,
// its last 30 days included, so that the ban is replayed in the document.
func TestGroupCheckpointRecentBan(t *testing.T) {
	ctx := context.Background()
	clk := newClock(time.Now().Unix())
	a, b, n, g := trio(t, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.GroupSettingsDefault)
	for i := range 20 {
		if err := a.eng.SetGroupSettings(ctx, g.ID, fmt.Sprintf("Family %d", i), msfp.GroupSettingsDefault); err != nil {
			t.Fatal(err)
		}
	}
	settle(a, b, n)
	clk.Add(31 * 24 * time.Hour)
	gb, _ := b.eng.Group(ctx, g.ID)
	bID := memberNamed(gb, "B")
	s, _ := wire.ComputeGroup(g.ID, b.eng.GroupEnvelopesForTest(ctx, g.ID))
	var notes []wire.Envelope
	for i := range int64(2) {
		notes = append(notes, b.eng.SignGroupEventForTest(g.ID, wire.Event{Type: "x-note", Seq: s.Highest(bID) + 1 + i, Date: clk.Now().Unix()}))
	}
	for _, c := range []*server{a, n} {
		if err := c.eng.ReceiveForTest(ctx, g.ID, notes); err != nil {
			t.Fatal(err)
		}
	}
	defer msfp.SetCheckpointAboveForTest(10)()
	if err := a.eng.Ban(ctx, g.ID, bID, ""); err != nil {
		t.Fatal(err)
	}
	settle(a, n)
	ra, _ := a.eng.GroupRecordForTest(ctx, g.ID)
	sel, ok := wire.Selected(wire.Checkpoints(g.ID, envelopesOf(ra)))
	if !ok {
		t.Fatal("no checkpoint after a recent ban")
	}
	if sel.Watermarks[bID] != s.Highest(bID)+2 {
		t.Errorf("B raised up to %d, want the ban's lastSeq %d", sel.Watermarks[bID], s.Highest(bID)+2)
	}
	for i, c := range []*server{a, n} {
		r, _ := c.eng.GroupRecordForTest(ctx, g.ID)
		if r.Wrong != nil {
			t.Errorf("%s holds a wrong-document proof", []string{"A", "N"}[i])
		}
		if v, _ := c.eng.Group(ctx, g.ID); len(v.Members) != 2 {
			t.Errorf("%s: %d members after the ban", []string{"A", "N"}[i], len(v.Members))
		}
	}
}

func envelopesOf(r *msfp.GroupRecord) []wire.Envelope {
	var out []wire.Envelope
	for _, ev := range append(slices.Clone(r.Events), r.Held...) {
		out = append(out, wire.Envelope{Payload: ev.Event, Signature: ev.Signature})
	}
	return out
}

// group-sync goes on from a cursor (MSFP groups section 8.1): a newcomer
// that takes the checkpoint from the first page still gets the rest of
// the retired events, and a caller naming another checkpoint gets every
// event once across the pages.
func TestGroupSyncCursor(t *testing.T) {
	ctx := context.Background()
	clk := newClock(time.Now().Unix())
	// A alone signs more than a page of owner events (pages of 25 here),
	// which a copy keeps once retired. B joins after.
	a := newServer(t, msfp.Config{Name: func() string { return "A" }, Clock: clk})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	defer msfp.SetSyncPageForTest(25)()
	for i := range 60 {
		if err := a.eng.SetGroupSettings(ctx, g.ID, fmt.Sprintf("Family %d", i), msfp.GroupSettingsDefault); err != nil {
			t.Fatal(err)
		}
	}
	clk.Add(31 * 24 * time.Hour)
	defer msfp.SetCheckpointAboveForTest(10)()
	b := newServer(t, msfp.Config{Name: func() string { return "B" }, Clock: clk})
	joinGroup(t, a, b, g.ID)
	settle(a, b)
	ra, _ := a.eng.GroupRecordForTest(ctx, g.ID)
	if ra.Document == "" || len(ra.Events) <= 50 {
		t.Fatalf("A: document %v, %d events kept", ra.Document != "", len(ra.Events))
	}
	ids := func(envs []wire.Envelope) []string {
		var out []string
		for _, e := range envs {
			_, id, _ := wire.CheckEvent(e, g.ID, clk.Now())
			out = append(out, id)
		}
		slices.Sort(out)
		return out
	}
	all := ids(envelopesOf(ra))

	// Pages, by hand: every event once, the state document on the first.
	onA := peerNamed(t, b, "A")
	var got []wire.Envelope
	after, pages := "", 0
	for {
		var ans struct {
			Events []wire.Envelope `json:"events"`
			State  string          `json:"state"`
			More   bool            `json:"more"`
			Next   string          `json:"next"`
		}
		req := map[string]any{"group": g.ID, "have": map[string]int64{}, "checkpoint": "another"}
		if after != "" {
			req["after"] = after
		}
		if status, err := b.eng.CallForTest(ctx, onA.ID, "group-sync", req, &ans); err != nil || status != 200 {
			t.Fatalf("group-sync: %d %v", status, err)
		}
		if (ans.State != "") != (pages == 0) {
			t.Errorf("page %d: state %v", pages, ans.State != "")
		}
		got = append(got, ans.Events...)
		pages++
		if !ans.More {
			break
		}
		if ans.Next == "" || pages > 10 {
			t.Fatalf("page %d: more without next", pages)
		}
		after = ans.Next
	}
	if pages < 2 || !slices.Equal(ids(got), all) {
		t.Errorf("%d pages, %d events, want the %d A keeps, once each", pages, len(got), len(all))
	}

	// B's copy from nothing, by group-sync alone: it takes the checkpoint
	// from the first page, and still gets the rest.
	if err := b.eng.EmptyGroupForTest(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.eng.SyncWithForTest(ctx, g.ID, onA.ID); err != nil {
		t.Fatal(err)
	}
	ra, _ = a.eng.GroupRecordForTest(ctx, g.ID)
	rb, _ := b.eng.GroupRecordForTest(ctx, g.ID)
	if missing := len(ids(envelopesOf(ra))) - len(ids(envelopesOf(rb))); missing != 0 || rb.Document != ra.Document {
		t.Errorf("B lacks %d of A's events; same document %v", missing, rb.Document == ra.Document)
	}
}

// A checkpoint over a wrong document (groups section 3.7): B, which holds
// every event it covers, finds it and names it; N fetches it from B with
// group-proof and checks it. Both freeze the owner: its later events
// don't count.
func TestGroupWrongDocument(t *testing.T) {
	ctx := context.Background()
	clk := newClock(time.Now().Unix())
	a, b, n, g := trio(t, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.Config{Clock: clk}, msfp.GroupSettingsDefault)
	for i := range 5 {
		if err := a.eng.SetGroupSettings(ctx, g.ID, fmt.Sprintf("Family %d", i), msfp.GroupSettingsDefault); err != nil {
			t.Fatal(err)
		}
	}
	settle(a, b, n)
	clk.Add(31 * 24 * time.Hour)

	// A sums its own events up, then signs over a document renamed.
	ra, _ := a.eng.GroupRecordForTest(ctx, g.ID)
	envs := envelopesOf(ra)
	s, _ := wire.ComputeGroupFrom(g.ID, envs, nil)
	me := wire.Encode64(a.eng.PublicKeyForTest())
	wm := map[string]int64{me: s.Highest(me)}
	doc, covered, err := wire.CheckpointDocument(g.ID, envs, nil, wm, s.OwnerSeq+1)
	if err != nil {
		t.Fatal(err)
	}
	bad := []byte(strings.Replace(string(doc), `"name":"Family 4"`, `"name":"Family, as A alone says"`, 1))
	if string(bad) == string(doc) {
		t.Fatalf("no name to change in %s", doc)
	}
	cp := a.eng.SignGroupEventForTest(g.ID, wire.Event{Type: wire.EventCheckpoint, Seq: s.Highest(me) + 1, Date: clk.Now().Unix(),
		OwnerSeq: s.OwnerSeq + 1, Watermarks: wm, State: wire.StateHash(bad), Covered: covered})
	// The honest document makes no proof; the renamed one does.
	var mine []wire.Envelope // what it covers: A's events
	for _, e := range envs {
		if ev, _, err := wire.CheckEvent(e, g.ID, clk.Now()); err == nil && ev.Member == me {
			mine = append(mine, e)
		}
	}
	if wrong, err := wire.WrongDocument(g.ID, envs, a.eng.SignGroupEventForTest(g.ID, wire.Event{Type: wire.EventCheckpoint,
		Seq: s.Highest(me) + 1, Date: clk.Now().Unix(), OwnerSeq: s.OwnerSeq + 1, Watermarks: wm, State: wire.StateHash(doc),
		Covered: covered}), doc, nil, nil, mine); err != nil || wrong {
		t.Errorf("the honest document: wrong %v, %v", wrong, err)
	}
	if wrong, err := wire.WrongDocument(g.ID, envs, cp, bad, nil, nil, mine); err != nil || !wrong {
		t.Errorf("the renamed document: wrong %v, %v", wrong, err)
	}
	// The same checkpoint signed by B, a member: no proof against A.
	forged := b.eng.SignGroupEventForTest(g.ID, wire.Event{Type: wire.EventCheckpoint, Seq: 1000, Date: clk.Now().Unix(),
		OwnerSeq: s.OwnerSeq + 1, Watermarks: wm, State: wire.StateHash(bad), Covered: covered})
	if wrong, err := wire.WrongDocument(g.ID, envs, forged, bad, nil, nil, mine); err == nil || wrong {
		t.Errorf("a member's checkpoint proves %v (%v)", wrong, err)
	}

	if err := b.eng.ReceiveWithStateForTest(ctx, g.ID, []wire.Envelope{cp}, bad); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	for i, c := range []*server{b, n} {
		r, _ := c.eng.GroupRecordForTest(ctx, g.ID)
		if r.Wrong == nil {
			t.Fatalf("%s holds no proof", []string{"B", "N"}[i])
		}
		if r.Wrong.OwnerSeq != s.OwnerSeq+1 || len(r.Wrong.Events) == 0 {
			t.Errorf("%s: proof at ownerSeq %d with %d events", []string{"B", "N"}[i], r.Wrong.OwnerSeq, len(r.Wrong.Events))
		}
	}
	// Frozen everywhere: A's copy took the proof too, and refuses its own
	// owner event; one signed by hand counts on no copy.
	if r, _ := a.eng.GroupRecordForTest(ctx, g.ID); r.Wrong == nil {
		t.Error("A holds no proof")
	}
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family, after", msfp.GroupSettingsDefault); !errors.Is(err, msfp.ErrNoRight) {
		t.Errorf("A renames a group it is frozen in: %v", err)
	}
	after := a.eng.SignGroupEventForTest(g.ID, wire.Event{Type: wire.EventSettings, Seq: s.Highest(me) + 2, Date: clk.Now().Unix(),
		OwnerSeq: s.OwnerSeq + 2, Name: "Family, after"})
	for i, c := range []*server{b, n} {
		if err := c.eng.ReceiveForTest(ctx, g.ID, []wire.Envelope{after}); err != nil {
			t.Fatal(err)
		}
		if v, _ := c.eng.Group(ctx, g.ID); v.Name == "Family, after" {
			t.Errorf("%s: the frozen owner renamed the group", []string{"B", "N"}[i])
		}
	}
}
