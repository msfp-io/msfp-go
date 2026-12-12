package msfp_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/msfp-io/msfp-go/wire"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/msfp-io/msfp-go"
)

// joinGroup has member redeem a code inviter makes for the group, and the
// inviter's operator accept it (MSFP groups sections 2 and 4).
func joinGroup(t *testing.T, inviter, member *server, group string) {
	t.Helper()
	ctx := context.Background()
	code, view, err := inviter.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: group})
	if err != nil {
		t.Fatal(err)
	}
	if view.Group != group || view.Uses != 1 {
		t.Errorf("code view: %+v", view)
	}
	if pv, err := member.eng.ReadCode(ctx, code); err != nil || pv.Group != group || pv.GroupName == "" {
		t.Errorf("preview: %+v, %v", pv, err)
	}
	theirs, err := member.eng.RedeemCode(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	var ours string
	peers, _ := inviter.eng.Peers(ctx)
	for _, p := range peers {
		if p.State == msfp.Ours {
			ours = p.ID
		}
	}
	if _, err := inviter.eng.Accept(ctx, ours); err != nil {
		t.Fatal(err)
	}
	waitAll(inviter, member)
	_ = theirs
}

// settle waits until the servers' background work, which starts work on
// each other, is over.
func settle(servers ...*server) {
	for range 8 {
		waitAll(servers...)
		time.Sleep(20 * time.Millisecond)
	}
}

func memberIDs(v msfp.GroupView) []string {
	var out []string
	for _, m := range v.Members {
		out = append(out, m.ID)
	}
	slices.Sort(out)
	return out
}

// Three servers: A founds Family and invites B, then N; N's request
// reaches B through A, B accepts, and B and N pair through the group.
func TestGroupJoinAndPair(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	n := newServer(t, msfp.Config{Name: func() string { return "N" }})

	if _, err := a.eng.CreateGroup(ctx, " ", msfp.GroupSettingsDefault); !errors.Is(err, msfp.ErrCodeOptions) {
		t.Errorf("a group without a name: %v", err)
	}
	if _, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettings{WaitDays: 31, CapPerDay: 5}); !errors.Is(err, msfp.ErrCodeOptions) {
		t.Errorf("31 days: %v", err)
	}
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	if g.Role != "owner" || g.Name != "Family" || len(g.Members) != 1 {
		t.Fatalf("founded: %+v", g)
	}
	joinGroup(t, a, b, g.ID)
	gb, err := b.eng.Group(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gb.Role != "member" || len(gb.Members) != 2 || gb.Owner != g.Me {
		t.Fatalf("B's copy: %+v", gb)
	}
	if ev, ok := has[msfp.GroupJoined](b.events); !ok || ev.Group != g.ID || ev.GroupName != "Family" {
		t.Errorf("B's GroupJoined: %+v", ev)
	}

	joinGroup(t, a, n, g.ID)
	settle(a, b, n)
	ga, _ := a.eng.Group(ctx, g.ID)
	gn, _ := n.eng.Group(ctx, g.ID)
	gb, _ = b.eng.Group(ctx, g.ID)
	if !slices.Equal(memberIDs(ga), memberIDs(gn)) || !slices.Equal(memberIDs(ga), memberIDs(gb)) || len(ga.Members) != 3 {
		t.Fatalf("copies differ: A %v, B %v, N %v", memberIDs(ga), memberIDs(gb), memberIDs(gn))
	}
	if len(gb.Requests) != 1 || gb.Requests[0].Name != "N" {
		t.Fatalf("B's requests: %+v", gb.Requests)
	}
	if ev, ok := has[msfp.GroupRequestWaiting](b.events); !ok || ev.Mail != gb.Requests[0].Mail || ev.Name != "N" {
		t.Errorf("B's GroupRequestWaiting: %+v", ev)
	}
	if !slices.ContainsFunc(b.events.all(), func(ev msfp.Event) bool {
		c, ok := ev.(msfp.GroupChanged)
		return ok && slices.Contains(c.Types, "joined")
	}) {
		t.Errorf("B saw no GroupChanged with joined: %+v", b.events.all())
	}
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	var onB, onN msfp.PeerView
	for _, p := range mustPeers(t, b) {
		if p.Name == "N" {
			onB = p
		}
	}
	for _, p := range mustPeers(t, n) {
		if p.Name == "B" {
			onN = p
		}
	}
	if onB.State != msfp.Paired || onN.State != msfp.Paired {
		t.Fatalf("B and N: %+v / %+v", onB, onN)
	}
	if onB.ByHand || len(onB.Groups) != 1 || onB.Groups[0] != g.ID {
		t.Fatalf("B's link with N: by hand %v, groups %v", onB.ByHand, onB.Groups)
	}
	if _, err := b.eng.Group(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
}

func mustPeers(t *testing.T, s *server) []msfp.PeerView {
	t.Helper()
	ps, err := s.eng.Peers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// A ban ends the banned server's links made only through the group, and
// its copy of the group; a member that leaves keeps its links by hand;
// dissolving removes the group everywhere.
func TestGroupBanLeaveDissolve(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	n := newServer(t, msfp.Config{Name: func() string { return "N" }})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	joinGroup(t, a, n, g.ID)
	settle(a, b, n)
	gb, _ := b.eng.Group(ctx, g.ID)
	if len(gb.Requests) != 1 {
		t.Fatalf("B's requests: %+v", gb.Requests)
	}
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	nID := ""
	for _, m := range gb.Members {
		if m.Name == "N" {
			nID = m.ID
		}
	}
	if err := a.eng.Ban(ctx, g.ID, nID, "testing"); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	for _, p := range mustPeers(t, b) {
		if p.Name == "N" {
			t.Errorf("B still has N: %+v", p)
		}
	}
	if _, err := n.eng.Group(ctx, g.ID); err == nil {
		t.Error("N still has the group")
	}
	if ev, ok := has[msfp.GroupLeft](n.events); !ok || ev.Why != "banned" || ev.Reason != "testing" {
		t.Errorf("N's GroupLeft: %+v", ev)
	}
	ga, _ := a.eng.Group(ctx, g.ID)
	if len(ga.Banned) != 1 || ga.Banned[0].Reason != "testing" || ga.Banned[0].Name != "N" || ga.Banned[0].Fingerprint == "" {
		t.Errorf("A's bans: %+v", ga.Banned)
	}

	// B leaves, asking A to stay linked: the link waits for A's answer
	// (core section 7.7), and A accepts it.
	aOnB := mustPeers(t, b)[0].ID
	if err := b.eng.LeaveGroup(ctx, g.ID, []string{aOnB}); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if _, err := b.eng.Group(ctx, g.ID); err == nil {
		t.Error("B still has the group it left")
	}
	if ev, ok := has[msfp.GroupLeft](b.events); !ok || ev.Why != "left" {
		t.Errorf("B's GroupLeft: %+v", ev)
	}
	if p := mustPeers(t, b); len(p) != 1 || p[0].State != msfp.Paired || !p[0].IndividualAsked {
		t.Fatalf("B's link with A, asked: %+v", p)
	}
	var bOnA string
	for _, p := range mustPeers(t, a) {
		if p.Name == "B" {
			bOnA = p.ID
			if !p.IndividualAsks {
				t.Errorf("A isn't asked: %+v", p)
			}
		}
	}
	if _, err := a.eng.AskIndividual(ctx, bOnA); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if p := mustPeers(t, b); len(p) != 1 || !p[0].Individual {
		t.Errorf("B's link with A, individual: %+v", p)
	}
	ga, _ = a.eng.Group(ctx, g.ID)
	if len(ga.Members) != 1 {
		t.Errorf("A's members after B left: %+v", ga.Members)
	}
	if err := a.eng.DissolveGroup(ctx, g.ID, true); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if _, err := a.eng.Group(ctx, g.ID); err == nil {
		t.Error("A still has the dissolved group")
	}
	if ev, ok := has[msfp.GroupLeft](a.events); !ok || ev.Why != "dissolved" {
		t.Errorf("A's GroupLeft: %+v", ev)
	}
}

// A member that rotates its key tells its groups (rotated), and its
// events under the new key count on the others' copies.
// A's key is stolen while B is in its group: B follows A to its next key
// and keeps A's revoked and rotated events, so A's next owner event, signed
// under the new key, counts there (groups 3.3; core 12.6). Here A's pushes
// reach B after its revoke and before its rotate, and B, holding A
// suspended, refuses them: the group-sync A runs once B moved to its new
// key brings them.
func TestGroupKeyStolen(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	settle(a, b)
	revoked := make(chan struct{})
	var once sync.Once
	b.mu.Lock()
	inner := b.h
	b.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/group-push") {
			select {
			case <-revoked:
			case <-time.After(5 * time.Second):
			}
		}
		inner.ServeHTTP(w, r)
		if strings.HasSuffix(r.URL.Path, "/revoke") {
			once.Do(func() { close(revoked) })
		}
	})
	b.mu.Unlock()
	if rotated, err := a.eng.KeyStolen(ctx, "", false); err != nil || !rotated {
		t.Fatal(rotated, err)
	}
	settle(a, b)
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family and friends", msfp.GroupSettingsDefault); err != nil {
		t.Fatal(err)
	}
	settle(a, b)
	refused := 0
	b.mu.Lock()
	for _, x := range b.log {
		if strings.HasSuffix(x.path, "/group-push") && x.status == http.StatusNotFound {
			refused++
		}
	}
	b.mu.Unlock()
	if refused == 0 {
		t.Fatal("no push was refused: the test didn't reproduce the race")
	}
	gb, _ := b.eng.Group(ctx, g.ID)
	if gb.Name != "Family and friends" {
		t.Errorf("B's copy after A's stolen key: %+v", gb)
	}
}

func TestGroupKeyRotation(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	settle(a, b)
	if err := a.eng.Rotate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	settle(a, b)
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family and friends", msfp.GroupSettingsDefault); err != nil {
		t.Fatal(err)
	}
	settle(a, b)
	gb, _ := b.eng.Group(ctx, g.ID)
	if gb.Name != "Family and friends" {
		t.Errorf("B's copy after A rotated: %+v", gb)
	}
	aServer, _ := a.eng.Server(ctx)
	for _, m := range gb.Members {
		if m.Role == "owner" && m.Fingerprint != aServer.Fingerprint {
			t.Errorf("A's key in B's copy: %s, A is %s", m.Fingerprint, aServer.Fingerprint)
		}
	}
}

// trio makes A (the owner, founding Family), B and N, both invited by A,
// with N's request to B accepted: B and N linked through the group only.
func trio(t *testing.T, cfgA, cfgB, cfgN msfp.Config, settings msfp.GroupSettings) (a, b, n *server, g msfp.GroupView) {
	t.Helper()
	ctx := context.Background()
	named := func(c msfp.Config, name string) msfp.Config {
		c.Name = func() string { return name }
		return c
	}
	a = newServer(t, named(cfgA, "A"))
	b = newServer(t, named(cfgB, "B"))
	n = newServer(t, named(cfgN, "N"))
	g, err := a.eng.CreateGroup(ctx, "Family", settings)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	joinGroup(t, a, n, g.ID)
	settle(a, b, n)
	return a, b, n, g
}

func peerNamed(t *testing.T, s *server, name string) msfp.PeerView {
	t.Helper()
	for _, p := range mustPeers(t, s) {
		if p.Name == name {
			return p
		}
	}
	return msfp.PeerView{}
}

func memberNamed(v msfp.GroupView, name string) string {
	for _, m := range v.Members {
		if m.Name == name {
			return m.ID
		}
	}
	return ""
}

// B offers its films to the group, with a pool of one stream: N, linked
// to B through the group alone, sees them and plays one; a second is
// refused while the first plays (groups section 9).
func TestGroupOffersAndPool(t *testing.T) {
	ctx := context.Background()
	h := filmHost()
	h.libs = []msfp.Library{{ID: "films", Name: "Films"}}
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{Catalog: h, Playback: h, Media: h}, msfp.Config{}, msfp.GroupSettingsDefault)
	gb, _ := b.eng.Group(ctx, g.ID)
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if err := b.eng.SetGroupOffers(ctx, g.ID, []string{"films"}); err != nil {
		t.Fatal(err)
	}
	if libs, err := b.eng.GroupOffers(ctx, g.ID); err != nil || !slices.ContainsFunc(libs, func(l msfp.Library) bool { return l.ID == "films" && l.Offered }) {
		t.Errorf("B's group offers: %+v, %v", libs, err)
	}
	if err := b.eng.SetGroupPool(ctx, g.ID, msfp.Limits{Streams: 1, Transcodes: 0}); err != nil {
		t.Fatal(err)
	}
	onN := peerNamed(t, n, "B")
	if onN.State != msfp.Paired {
		t.Fatalf("N's link with B: %+v", onN)
	}
	n.eng.Check(ctx, onN.ID)
	libs, err := n.eng.TheirLibraries(ctx, onN.ID)
	if err != nil || len(libs) != 1 || libs[0].Name != "Films" {
		t.Fatalf("B's libraries, as N sees them: %+v %v", libs, err)
	}
	if v, _ := n.eng.Peer(ctx, onN.ID); v.TheirLimits == nil || v.TheirLimits.Streams != 1 {
		t.Errorf("the limits B tells N: %+v", v.TheirLimits)
	}
	n.eng.SetWants(ctx, onN.ID, []string{libs[0].ID})
	if _, err := n.eng.ReadNow(ctx, onN.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := n.eng.Play(ctx, onN.ID, msfp.PlayRequest{Title: "movie/tmdb/949"}); err != nil {
		t.Fatalf("a play through the group's pool: %v", err)
	}
	if _, err := n.eng.Play(ctx, onN.ID, msfp.PlayRequest{Title: "movie/tmdb/949"}); !errors.Is(err, msfp.ErrStreamLimitReached) {
		t.Errorf("a second play, past the pool of one: %v", err)
	}
}

// Automatically accepting new members (groups section 4.1): B accepts a
// newcomer's request at once; C, which doesn't, keeps it waiting.
func TestGroupAcceptNewMembers(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	c := newServer(t, msfp.Config{Name: func() string { return "C" }})
	n := newServer(t, msfp.Config{Name: func() string { return "N" }})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	joinGroup(t, a, c, g.ID)
	settle(a, b, c)
	if err := b.eng.SetGroupAnswer(ctx, g.ID, true); err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, n, g.ID)
	settle(a, b, c, n)
	if p := peerNamed(t, b, "N"); p.State != msfp.Paired {
		t.Errorf("B didn't accept N at once: %+v", p)
	}
	// C's request, from before B turned it on, still waits for B's operator.
	gb, _ := b.eng.Group(ctx, g.ID)
	for _, r := range gb.Requests {
		if r.Name == "N" {
			t.Errorf("N's request waits on B: %+v", r)
		}
	}
	gc, _ := c.eng.Group(ctx, g.ID)
	if !slices.ContainsFunc(gc.Requests, func(r msfp.GroupRequestView) bool { return r.Name == "N" }) {
		t.Errorf("C's request from N doesn't wait: %+v", gc.Requests)
	}
}

// A newcomer that can't be called: the member accepting answers by mail,
// and the newcomer calls group-pair itself (groups section 4.2).
func TestGroupUncallableNewcomer(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	n := newServer(t, msfp.Config{Name: func() string { return "N" }})
	if err := n.eng.SetUncallable(ctx, true); err != nil {
		t.Fatal(err)
	}
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	joinGroup(t, a, n, g.ID)
	// N learns it is paired by its own hello, then reads the list.
	for range 3 {
		n.eng.RunOnce(ctx)
		n.eng.SyncGroupsForTest(ctx)
		settle(a, b, n)
	}
	gb, _ := b.eng.Group(ctx, g.ID)
	if len(gb.Requests) != 1 {
		t.Fatalf("B's requests from N: %+v", gb.Requests)
	}
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	n.eng.SyncGroupsForTest(ctx)
	settle(a, b, n)
	if p := peerNamed(t, n, "B"); p.State != msfp.Paired {
		t.Errorf("N's link with B: %+v", p)
	}
	if p := peerNamed(t, b, "N"); p.State != msfp.Paired || p.Inbound != msfp.InboundNo {
		t.Errorf("B's link with N: %+v", p)
	}
}

// An answer N never asked for (it names no request N sent B) is dropped:
// no member makes another pair by mail (groups section 4.2). The real
// answer, to N's own request, still links them.
func TestGroupUnaskedAnswer(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	n := newServer(t, msfp.Config{Name: func() string { return "N" }})
	if err := n.eng.SetUncallable(ctx, true); err != nil {
		t.Fatal(err)
	}
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	joinGroup(t, a, n, g.ID)
	for range 3 {
		n.eng.RunOnce(ctx)
		n.eng.SyncGroupsForTest(ctx)
		settle(a, b, n)
	}
	gb, _ := b.eng.Group(ctx, g.ID)
	if len(gb.Requests) != 1 {
		t.Fatalf("B's requests from N: %+v", gb.Requests)
	}
	nID := memberView(gb, "N").ID
	if err := b.eng.SendMailForTest(ctx, g.ID, nID, "answer", "not-a-request-of-N"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		settle(a, b, n)
		n.eng.SyncGroupsForTest(ctx)
	}
	settle(a, b, n)
	if p := peerNamed(t, n, "B"); p.State == msfp.Paired {
		t.Fatalf("N paired with B on an answer it never asked for: %+v", p)
	}
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	n.eng.SyncGroupsForTest(ctx)
	settle(a, b, n)
	if p := peerNamed(t, n, "B"); p.State != msfp.Paired {
		t.Errorf("N's link with B after the real answer: %+v", p)
	}
}

// Roles: an admin invites, a member can't; the owner gives the group to
// its heir; an unban lets a server back; a block ends a member's link and
// those of the members it invited.
func TestGroupRoles(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	ga, _ := a.eng.Group(ctx, g.ID)
	bID, nID := memberNamed(ga, "B"), memberNamed(ga, "N")
	if _, _, err := n.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: g.ID}); !errors.Is(err, msfp.ErrNoRight) {
		t.Errorf("a member's code: %v", err)
	}
	if err := a.eng.SetAdmin(ctx, g.ID, bID, true); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	c := newServer(t, msfp.Config{Name: func() string { return "C" }})
	joinGroup(t, b, c, g.ID)
	settle(a, b, n, c)
	ga, _ = a.eng.Group(ctx, g.ID)
	cID := memberNamed(ga, "C")
	if cID == "" || len(ga.Members) != 4 {
		t.Fatalf("C invited by the admin B: %+v", ga.Members)
	}
	// N blocks B and the members it invited: C.
	if err := n.eng.Block(ctx, g.ID, bID, true); err != nil {
		t.Fatal(err)
	}
	if p := peerNamed(t, n, "B"); p.ID != "" {
		t.Errorf("N still linked with B: %+v", p)
	}
	// N, a member, can't ban.
	if err := n.eng.Ban(ctx, g.ID, cID, ""); !errors.Is(err, msfp.ErrNoRight) {
		t.Errorf("a member's ban: %v", err)
	}
	if err := a.eng.Ban(ctx, g.ID, nID, ""); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n, c)
	if err := a.eng.Unban(ctx, g.ID, nID); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n, c)
	if ga, _ = a.eng.Group(ctx, g.ID); len(ga.Banned) != 0 {
		t.Errorf("bans after the unban: %+v", ga.Banned)
	}
	if memberNamed(ga, "N") != "" {
		t.Error("an unbanned server is a member again without a new invitation")
	}
	// The owner names C its heir, then steps down: C owns the group.
	if err := a.eng.SetHeir(ctx, g.ID, cID); err != nil {
		t.Fatal(err)
	}
	if err := a.eng.GiveGroup(ctx, g.ID, ""); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n, c)
	if gc, _ := c.eng.Group(ctx, g.ID); gc.Role != "owner" || gc.Owner != cID {
		t.Errorf("C after A stepped down: role %s, owner %s", gc.Role, gc.Owner)
	}
	if err := a.eng.SetAdmin(ctx, g.ID, bID, false); !errors.Is(err, msfp.ErrNoRight) {
		t.Errorf("A, no longer the owner, removing an admin: %v", err)
	}
}

// memberView is a member of a group view, by name.
func memberView(v msfp.GroupView, name string) msfp.GroupMemberView {
	for _, m := range v.Members {
		if m.Name == name {
			return m
		}
	}
	return msfp.GroupMemberView{}
}

// B refuses N's request, then lifts the refusal and asks N itself; N
// accepts, and the two pair through the group.
func TestGroupRefuseThenAsk(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	gb, _ := b.eng.Group(ctx, g.ID)
	gn, _ := n.eng.Group(ctx, g.ID)
	if len(gb.Requests) != 1 || !memberView(gn, "B").Asked {
		t.Fatalf("N's request: B's %+v, N's view of B %+v", gb.Requests, memberView(gn, "B"))
	}
	if err := b.eng.RefuseRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	gb, _ = b.eng.Group(ctx, g.ID)
	nID := memberView(gb, "N").ID
	if len(gb.Requests) != 0 || !memberView(gb, "N").Refused {
		t.Fatalf("after refusing: %+v, N %+v", gb.Requests, memberView(gb, "N"))
	}
	if err := b.eng.LiftRefusal(ctx, g.ID, nID); err != nil {
		t.Fatal(err)
	}
	if err := b.eng.RequestMember(ctx, g.ID, nID); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	gb, _ = b.eng.Group(ctx, g.ID)
	if m := memberView(gb, "N"); m.Refused || !m.Asked {
		t.Fatalf("B's view of N after asking: %+v", m)
	}
	gn, _ = n.eng.Group(ctx, g.ID)
	i := slices.IndexFunc(gn.Requests, func(r msfp.GroupRequestView) bool { return r.Name == "B" })
	if i < 0 {
		t.Fatalf("N has no request from B: %+v", gn.Requests)
	}
	if err := n.eng.AcceptRequest(ctx, g.ID, gn.Requests[i].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if p := peerNamed(t, b, "N"); p.State != msfp.Paired {
		t.Fatalf("B and N: %+v", p)
	}
}

// A and B, paired by hand, then A's group code: B joins through the
// pairing (group-join), A's operator accepts, and the list follows. C,
// paired with A too, is refused, and gives up on its side.
func TestGroupJoinWhenPaired(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	c := newServer(t, msfp.Config{Name: func() string { return "C" }})
	aB, _ := pair(t, a, b)
	aC, _ := pair(t, a, c)
	settle(a, b, c)
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := a.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: g.ID, Uses: 3})
	if err != nil {
		t.Fatal(err)
	}
	if pv, err := b.eng.ReadCode(ctx, code); err != nil || pv.GroupName != "Family" {
		t.Fatalf("preview from a peer: %+v, %v", pv, err)
	}
	if _, err := b.eng.RedeemCode(ctx, code); err != nil {
		t.Fatalf("B joining through the pairing: %v", err)
	}
	if _, err := b.eng.RedeemCode(ctx, code); !errors.Is(err, msfp.ErrAlreadyMember) {
		t.Errorf("twice: %v", err)
	}
	if gb, err := b.eng.Group(ctx, g.ID); err != nil || !gb.Joining {
		t.Fatalf("B's group while waiting: %+v, %v", gb, err)
	}
	ga, _ := a.eng.Group(ctx, g.ID)
	if len(ga.Joins) != 1 || ga.Joins[0].Peer != aB.ID || ga.Joins[0].Name != "B" {
		t.Fatalf("A's joins: %+v", ga.Joins)
	}
	if ev, ok := has[msfp.GroupJoinWaiting](a.events); !ok || ev.Peer != aB.ID {
		t.Errorf("A's GroupJoinWaiting: %+v", ev)
	}
	if err := a.eng.AcceptJoin(ctx, g.ID, aB.ID); err != nil {
		t.Fatal(err)
	}
	settle(a, b, c)
	gb, err := b.eng.Group(ctx, g.ID)
	if err != nil || gb.Joining || len(gb.Members) != 2 || gb.Role != "member" {
		t.Fatalf("B after A accepted: %+v, %v", gb, err)
	}
	if p := peerNamed(t, b, "A"); !p.ByHand || !slices.Contains(p.Groups, g.ID) {
		t.Errorf("B's link with A: by hand %v, groups %v", p.ByHand, p.Groups)
	}
	if p := peerNamed(t, a, "B"); !p.ByHand || !slices.Contains(p.Groups, g.ID) {
		t.Errorf("A's link with B: by hand %v, groups %v", p.ByHand, p.Groups)
	}
	if ga, _ = a.eng.Group(ctx, g.ID); len(ga.Joins) != 0 || len(ga.Members) != 2 {
		t.Errorf("A after accepting: joins %+v, members %d", ga.Joins, len(ga.Members))
	}

	// C: refused; nothing is sent, and its operator gives up.
	if _, err := c.eng.RedeemCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	if err := a.eng.RefuseJoin(ctx, g.ID, aC.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.eng.RefuseJoin(ctx, g.ID, aC.ID); !errors.Is(err, msfp.ErrNotFound) {
		t.Errorf("refused twice: %v", err)
	}
	if err := c.eng.LeaveGroup(ctx, g.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.eng.Group(ctx, g.ID); !errors.Is(err, msfp.ErrNotFound) {
		t.Errorf("C still has the group: %v", err)
	}
	if p := peerNamed(t, c, "A"); p.State != msfp.Paired {
		t.Errorf("C's pairing with A: %+v", p)
	}
}

// A join through group-join that nobody answers is dropped after 30 days,
// on both sides.
func TestGroupJoinGivenUp(t *testing.T) {
	ctx := context.Background()
	clk := newClock(1800000000)
	a := newServer(t, msfp.Config{Name: func() string { return "A" }, Clock: clk})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }, Clock: clk})
	pair(t, a, b)
	settle(a, b)
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := a.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: g.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.eng.RedeemCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	clk.Add(29 * 24 * time.Hour)
	_ = a.eng.RunOnce(ctx)
	_ = b.eng.RunOnce(ctx)
	if ga, _ := a.eng.Group(ctx, g.ID); len(ga.Joins) != 1 {
		t.Fatalf("A after 29 days: %+v", ga.Joins)
	}
	if _, err := b.eng.Group(ctx, g.ID); err != nil {
		t.Fatalf("B after 29 days: %v", err)
	}
	clk.Add(2 * 24 * time.Hour)
	_ = a.eng.RunOnce(ctx)
	_ = b.eng.RunOnce(ctx)
	settle(a, b)
	if ga, _ := a.eng.Group(ctx, g.ID); len(ga.Joins) != 0 {
		t.Errorf("A after 31 days: %+v", ga.Joins)
	}
	if _, err := b.eng.Group(ctx, g.ID); !errors.Is(err, msfp.ErrNotFound) {
		t.Errorf("B after 31 days: %v", err)
	}
}

// A copy that gets a group's events one call at a time, in reverse and
// shuffled orders, ends with the same group as the copy that signed them
// (groups sections 3.2 and 3.5): what can't count yet waits, then counts.
func TestGroupReceiveAnyOrder(t *testing.T) {
	ctx := context.Background()
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{}, msfp.Config{}, msfp.GroupSettingsDefault)
	ga, _ := a.eng.Group(ctx, g.ID)
	bID := memberNamed(ga, "B")
	if err := a.eng.SetAdmin(ctx, g.ID, bID, true); err != nil {
		t.Fatal(err)
	}
	if err := a.eng.SetHeir(ctx, g.ID, memberNamed(ga, "N")); err != nil {
		t.Fatal(err)
	}
	if err := a.eng.SetGroupSettings(ctx, g.ID, "Family and friends", msfp.GroupSettings{WaitDays: 1, CapPerDay: 9}); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	want, _ := a.eng.Group(ctx, g.ID)
	events := a.eng.GroupEnvelopesForTest(ctx, g.ID)
	if len(events) < 8 {
		t.Fatalf("only %d events", len(events))
	}
	summary := func(v msfp.GroupView) string {
		var ms []string
		for _, m := range v.Members {
			ms = append(ms, m.ID+":"+m.Role+":"+m.Name)
		}
		slices.Sort(ms)
		return fmt.Sprint(v.Name, v.Owner, v.Heir, v.Settings, ms)
	}
	orders := map[string][]wire.Envelope{"reversed": slices.Clone(events)}
	slices.Reverse(orders["reversed"])
	rng := rand.New(rand.NewPCG(3, 4))
	for i := range 3 {
		s := slices.Clone(events)
		rng.Shuffle(len(s), func(i, j int) { s[i], s[j] = s[j], s[i] })
		orders[fmt.Sprint("shuffled ", i)] = s
	}
	for name, order := range orders {
		c := newServer(t, msfp.Config{Name: func() string { return "C" }})
		if err := c.eng.SeedGroupForTest(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
		for _, ev := range order {
			if err := c.eng.ReceiveForTest(ctx, g.ID, []wire.Envelope{ev}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		waitAll(c)
		got, err := c.eng.Group(ctx, g.ID)
		if err != nil || summary(got) != summary(want) {
			t.Errorf("%s:\n%s\nwant\n%s (%v)", name, summary(got), summary(want), err)
		}
		if kept := len(c.eng.GroupEnvelopesForTest(ctx, g.ID)); kept != len(events) {
			t.Errorf("%s: %d events kept, want %d", name, kept, len(events))
		}
	}
}

// An event whose predecessors never come is dropped after 30 days (groups
// section 3.2); until then it is kept.
func TestGroupPendingDropped(t *testing.T) {
	ctx := context.Background()
	clk := newClock(1800000000)
	a := newServer(t, msfp.Config{Name: func() string { return "A" }, Clock: clk})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.eng.SetGroupSettings(ctx, g.ID, "", msfp.GroupSettings{WaitDays: 2, CapPerDay: 5}); err != nil {
		t.Fatal(err)
	}
	events := a.eng.GroupEnvelopesForTest(ctx, g.ID)
	last := events[len(events)-1]
	c := newServer(t, msfp.Config{Name: func() string { return "C" }, Clock: clk})
	if err := c.eng.SeedGroupForTest(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	// The settings event alone: its member's earlier events missing.
	if err := c.eng.ReceiveForTest(ctx, g.ID, []wire.Envelope{last}); err != nil {
		t.Fatal(err)
	}
	clk.Add(29 * 24 * time.Hour)
	_ = c.eng.ReceiveForTest(ctx, g.ID, nil)
	if n := len(c.eng.GroupEnvelopesForTest(ctx, g.ID)); n != 1 {
		t.Fatalf("after 29 days: %d events kept, want 1", n)
	}
	clk.Add(2 * 24 * time.Hour)
	_ = c.eng.ReceiveForTest(ctx, g.ID, nil)
	if n := len(c.eng.GroupEnvelopesForTest(ctx, g.ID)); n != 0 {
		t.Errorf("after 31 days: %d events kept, want 0", n)
	}
}

// No way in (groups section 6): ending a server's last pairing through a
// group is named before it ends; afterwards the group says so, and a
// request to a member is refused rather than kept where it can't leave.
func TestGroupNoWayIn(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	n := newServer(t, msfp.Config{Name: func() string { return "N" }})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	settle(a, b)
	peerNamed := func(s *server, name string) string {
		for _, p := range mustPeers(t, s) {
			if p.Name == name {
				return p.ID
			}
		}
		t.Fatalf("no peer %s", name)
		return ""
	}
	bOnA, aOnB := peerNamed(a, "B"), peerNamed(b, "A")
	for _, c := range []struct {
		s    *server
		peer string
	}{{a, bOnA}, {b, aOnB}} {
		cut, err := c.s.eng.GroupsCutBy(ctx, c.peer)
		if err != nil || len(cut) != 1 || cut[0].ID != g.ID || cut[0].Name != "Family" {
			t.Fatalf("cut by %s: %+v %v", c.peer, cut, err)
		}
	}
	// A second way in for A: ending B no longer cuts A off.
	joinGroup(t, a, n, g.ID)
	settle(a, b, n)
	if cut, err := a.eng.GroupsCutBy(ctx, bOnA); err != nil || len(cut) != 0 {
		t.Fatalf("A has N too: %+v %v", cut, err)
	}
	if cut, err := b.eng.GroupsCutBy(ctx, aOnB); err != nil || len(cut) != 1 {
		t.Fatalf("B's only way in is A: %+v %v", cut, err)
	}
	if err := b.eng.End(ctx, aOnB); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	gb, err := b.eng.Group(ctx, g.ID)
	if err != nil || !gb.NoWayIn {
		t.Fatalf("B: %+v %v", gb.NoWayIn, err)
	}
	if ga, _ := a.eng.Group(ctx, g.ID); ga.NoWayIn {
		t.Fatal("A has a way in, through N")
	}
	nID := ""
	for _, m := range gb.Members {
		if m.Name == "N" {
			nID = m.ID
		}
	}
	if err := b.eng.RequestMember(ctx, g.ID, nID); !errors.Is(err, msfp.ErrNoWayIn) {
		t.Fatalf("B's request: %v", err)
	}
}

// A member back in (groups section 2): cut off once its pairing with the
// owner ended, B uses a new code for the group, by pair; cut off again,
// then paired by hand, it uses one through group-join. Each time the link
// gains the group, nobody signs joined again, and events flow again.
func TestGroupBackIn(t *testing.T) {
	ctx := context.Background()
	a := newServer(t, msfp.Config{Name: func() string { return "A" }})
	b := newServer(t, msfp.Config{Name: func() string { return "B" }})
	g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
	if err != nil {
		t.Fatal(err)
	}
	joinGroup(t, a, b, g.ID)
	settle(a, b)
	peerNamed := func(s *server, name string) string {
		for _, p := range mustPeers(t, s) {
			if p.Name == name {
				return p.ID
			}
		}
		return ""
	}
	cut := func() {
		t.Helper()
		if err := b.eng.End(ctx, peerNamed(b, "A")); err != nil {
			t.Fatal(err)
		}
		settle(a, b)
		if gb, _ := b.eng.Group(ctx, g.ID); !gb.NoWayIn {
			t.Fatal("B isn't cut off")
		}
	}
	backIn := func(how, name string) {
		t.Helper()
		settle(a, b)
		ga, _ := a.eng.Group(ctx, g.ID)
		gb, _ := b.eng.Group(ctx, g.ID)
		if ga.NoWayIn || gb.NoWayIn || len(ga.Members) != 2 || len(gb.Members) != 2 {
			t.Fatalf("%s: A %v %d, B %v %d", how, ga.NoWayIn, len(ga.Members), gb.NoWayIn, len(gb.Members))
		}
		if err := a.eng.SetGroupSettings(ctx, g.ID, name, msfp.GroupSettingsDefault); err != nil {
			t.Fatal(err)
		}
		settle(a, b)
		if gb, _ := b.eng.Group(ctx, g.ID); gb.Name != name {
			t.Fatalf("%s: B's group is %q", how, gb.Name)
		}
	}
	// By pair: no pairing left with A.
	cut()
	joinGroup(t, a, b, g.ID)
	backIn("by pair", "Friends")

	// Through group-join: paired by hand with A first.
	cut()
	pair(t, b, a)
	settle(a, b)
	if gb, _ := b.eng.Group(ctx, g.ID); !gb.NoWayIn {
		t.Fatal("a pairing by hand is a way in")
	}
	code, _, err := a.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: g.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.eng.RedeemCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	ga, _ := a.eng.Group(ctx, g.ID)
	if len(ga.Joins) != 1 {
		t.Fatalf("A's joins: %+v", ga.Joins)
	}
	if err := a.eng.AcceptJoin(ctx, g.ID, ga.Joins[0].Peer); err != nil {
		t.Fatal(err)
	}
	backIn("through group-join", "Neighbours")
	// Linked through the group now: the code is refused, as before.
	code, _, _ = a.eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: g.ID})
	if _, err := b.eng.RedeemCode(ctx, code); !errors.Is(err, msfp.ErrAlreadyMember) {
		t.Fatalf("a third code: %v", err)
	}
}

// What a group shows here, as one choice for the whole group: everything
// its members offer, by default, without choosing server by server; a
// hidden library is read no more.
func TestGroupShows(t *testing.T) {
	ctx := context.Background()
	h := filmHost()
	h.libs = []msfp.Library{{ID: "films", Name: "Films"}}
	a, b, n, g := trio(t, msfp.Config{}, msfp.Config{Catalog: h, Playback: h, Media: h}, msfp.Config{}, msfp.GroupSettingsDefault)
	gb, _ := b.eng.Group(ctx, g.ID)
	if err := b.eng.AcceptRequest(ctx, g.ID, gb.Requests[0].Mail); err != nil {
		t.Fatal(err)
	}
	settle(a, b, n)
	if err := b.eng.SetGroupOffers(ctx, g.ID, []string{"films"}); err != nil {
		t.Fatal(err)
	}
	onN := peerNamed(t, n, "B")
	n.eng.Check(ctx, onN.ID)
	if kept, err := n.eng.ReadNow(ctx, onN.ID); err != nil || kept == 0 {
		t.Fatalf("N reads B's titles, shown by the group: %d %v", kept, err)
	}
	shows, err := n.eng.GroupShows(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bm msfp.GroupMemberShows
	for _, m := range shows.Members {
		if m.Name == "B" {
			bm = m
		}
	}
	if bm.Peer != onN.ID || len(bm.Libraries) != 1 || !bm.Libraries[0].Shown || bm.Libraries[0].Name != "Films" {
		t.Fatalf("B in N's shows: %+v", shows)
	}
	if err := n.eng.SetGroupShows(ctx, g.ID, []msfp.HiddenLibrary{{Member: bm.Member, Library: bm.Libraries[0].ID}}); err != nil {
		t.Fatal(err)
	}
	if kept, err := n.eng.ReadNow(ctx, onN.ID); err != nil || kept != 0 {
		t.Fatalf("N reads B's hidden library: %d %v", kept, err)
	}
	if shows, _ := n.eng.GroupShows(ctx, g.ID); shows.Members[0].Name == "B" && shows.Members[0].Libraries[0].Shown {
		t.Errorf("still shown: %+v", shows)
	}
}

// A newcomer leaving before its profile went out (made in the
// background, or not yet) sends it with its leave: the members take the
// leave (without the profile they couldn't, and never heard of it again).
func TestLeaveBeforeProfile(t *testing.T) {
	for _, made := range []bool{false, true} {
		t.Run(fmt.Sprintf("made %v", made), func(t *testing.T) {
			ctx := context.Background()
			a := newServer(t, msfp.Config{Name: func() string { return "A" }})
			b := newServer(t, msfp.Config{Name: func() string { return "B" }})
			g, err := a.eng.CreateGroup(ctx, "Family", msfp.GroupSettingsDefault)
			if err != nil {
				t.Fatal(err)
			}
			b.eng.LateJoinedForTest(made)
			joinGroup(t, a, b, g.ID)
			settle(a, b)
			if ga, _ := a.eng.Group(ctx, g.ID); len(ga.Members) != 2 {
				t.Fatalf("A's members before: %+v", ga.Members)
			}
			if err := b.eng.LeaveGroup(ctx, g.ID, nil); err != nil {
				t.Fatal(err)
			}
			settle(a, b)
			if ga, _ := a.eng.Group(ctx, g.ID); len(ga.Members) != 1 {
				t.Errorf("A still has B: %+v", ga.Members)
			}
		})
	}
}
