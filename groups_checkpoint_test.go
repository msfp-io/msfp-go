package msfp_test

import (
	"context"
	"fmt"
	"slices"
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
	// A newcomer's copy, from nothing: group-sync gives it the checkpoint
	// and its document, and the same state.
	c := newServer(t, msfp.Config{Name: func() string { return "C" }, Clock: clk})
	joinGroup(t, a, c, g.ID)
	settle(a, b, n, c)
	if v, _ := c.eng.Group(ctx, g.ID); v.Name != "Family, after" || len(v.Members) != 4 {
		t.Errorf("C: %q with %d members", v.Name, len(v.Members))
	}
}

func envelopesOf(r *msfp.GroupRecord) []wire.Envelope {
	var out []wire.Envelope
	for _, ev := range append(slices.Clone(r.Events), r.Held...) {
		out = append(out, wire.Envelope{Payload: ev.Event, Signature: ev.Signature})
	}
	return out
}
