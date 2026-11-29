package msfp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/msfp-io/msfp-go"
)

// lastReading is B's view of how its last reading of A went.
func (s *sharing) lastReading(t *testing.T) msfp.LastReading {
	t.Helper()
	v, err := s.b.eng.Peer(context.Background(), s.onB.ID)
	if err != nil || v.Reading == nil {
		t.Fatalf("B's view of A: %+v, %v", v.Reading, err)
	}
	return *v.Reading
}

// librariesWithKinds rewrites A's libraries answers as the previous draft
// sent them: each library with a kind.
var libraryID = regexp.MustCompile(`("id":"[^"]*")`)

func librariesWithKinds(path string, body []byte) ([]byte, bool) {
	if !strings.HasSuffix(path, "/libraries") {
		return nil, false
	}
	return libraryID.ReplaceAll(body, []byte(`$1,"kind":"movies"`)), true
}

// A peer answering in the previous draft's shapes (libraries with kinds,
// titles with kinds and no copies) fails the reading as older-draft;
// what was kept stays. Either mark alone isn't enough.
func TestReadFailureOlderDraft(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost()
	h.film("films", "movie/tmdb/1", "en")
	s := newSharing(t, h, msfp.Config{}, msfp.Config{})
	if r := s.lastReading(t); r.Failure != "" || r.At.IsZero() {
		t.Fatalf("a reading that read: %+v", r)
	}
	lib := s.libraryPub
	old := `{"titles":[{"key":"series/tmdb/1399","kind":"series","library":"` + lib + `"},` +
		`{"key":"movie/tmdb/949","kind":"movie","library":"` + lib + `","audio":["en"],"video":{"height":1080}},` +
		`{"key":"movie/tmdb/603","kind":"movie","library":"` + lib + `"}],"seq":4}`
	page := old
	libraries := true
	s.a.setRewrite(func(path string, _ http.Header, body []byte) ([]byte, bool) {
		if strings.HasSuffix(path, "/titles") {
			return []byte(page), true
		}
		if libraries {
			return librariesWithKinds(path, body)
		}
		return nil, false
	})
	_, err := s.b.eng.ReadNow(ctx, s.onB.ID)
	if !errors.Is(err, msfp.ErrUnreachable) {
		t.Fatalf("an older draft's answers: %v", err)
	}
	if r := s.lastReading(t); r.Failure != msfp.ReadOlderDraft || r.Refusal != "" {
		t.Errorf("its last reading: %+v", r)
	}
	if ev, ok := has[msfp.CatalogReadEnded](s.b.events); !ok || ev.Failure == "" {
		t.Errorf("the event: %+v", ev)
	}
	if keys := keysOf(s.peerTitles(t)); len(keys) != 1 || keys[0] != "movie/tmdb/1" {
		t.Errorf("B keeps %v", keys)
	}

	// The same titles, but the libraries of this draft: titles skipped
	// one by one, as a broken owner's; the reading reads.
	libraries = false
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil {
		t.Fatal(err)
	}
	if r := s.lastReading(t); r.Failure != "" {
		t.Errorf("without kinds in libraries: %+v", r)
	}
	sinceSent := func() bool {
		x := s.a.exchanges("titles")
		return !strings.Contains(x[len(x)-1].reqBody, `"since":0`)
	}
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil || !sinceSent() {
		t.Fatalf("a reading of changes: %v, since sent %v", err, sinceSent())
	}

	// Libraries with kinds, and a film with copies: this draft's.
	libraries = true
	page = `{"titles":[{"key":"movie/tmdb/2","kind":"movie","library":"` + lib + `","copies":[{"id":"v1","durationMs":1000,"mediaType":"video/matroska","size":5,"etag":"t1","audioTracks":[]}]},` +
		`{"key":"movie/tmdb/603","kind":"movie","library":"` + lib + `"}]}`
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil {
		t.Fatal(err)
	}
	if r := s.lastReading(t); r.Failure != "" {
		t.Errorf("a film with copies: %+v", r)
	}
	if sinceSent() {
		t.Error("libraries with kinds, and a reading of changes: its titles might not tell")
	}
	// Titles without kinds: not the previous draft either.
	page = `{"titles":[{"key":"movie/tmdb/603","library":"` + lib + `"}]}`
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil {
		t.Fatal(err)
	}
	// Only series and seasons on the page: nothing tells, the reading reads.
	page = `{"titles":[{"key":"series/tmdb/1399","kind":"series","library":"` + lib + `"}]}`
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil {
		t.Fatal(err)
	}
	// Back to the old shapes, read through TheirLibraries and the
	// scheduled readings' path: the same code.
	page = old
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err == nil || s.lastReading(t).Failure != msfp.ReadOlderDraft {
		t.Errorf("again: %v %+v", err, s.lastReading(t))
	}
}

// Each other way a reading fails has its code; none holds an address.
func TestReadFailures(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost()
	h.film("films", "movie/tmdb/1", "en")
	s := newSharing(t, h, msfp.Config{}, msfp.Config{})

	// An answer not of the call's form.
	s.a.setRewrite(func(path string, _ http.Header, body []byte) ([]byte, bool) {
		return []byte(`{"titles":{}}`), strings.HasSuffix(path, "/titles")
	})
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err == nil || s.lastReading(t).Failure != msfp.ReadNotUnderstood {
		t.Errorf("not understood: %v %+v", err, s.lastReading(t))
	}
	s.a.setRewrite(nil)

	// Too slow for the host's deadline.
	s.a.onRequest(func(*http.Request, []byte) { time.Sleep(300 * time.Millisecond) })
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	_, err := s.b.eng.ReadNow(short, s.onB.ID)
	cancel()
	if err == nil || s.lastReading(t).Failure != msfp.ReadTimeout {
		t.Errorf("timeout: %v %+v", err, s.lastReading(t))
	}
	// Cancelled by the host: not the peer's doing, nothing kept.
	before := s.lastReading(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	s.b.eng.ReadNow(cancelled, s.onB.ID)
	if r := s.lastReading(t); r != before {
		t.Errorf("a cancelled reading kept %+v", r)
	}
	s.a.onRequest(nil)
	time.Sleep(400 * time.Millisecond) // the slow answers out of the way

	// Plain refusals, unsigned: a proxy, or a server that lost its records.
	s.a.setDown(true)
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err == nil || s.lastReading(t).Failure != msfp.ReadRefusedUnsigned {
		t.Errorf("unsigned: %v %+v", err, s.lastReading(t))
	}
	s.a.setDown(false)

	// No answer at all. (After calls not answered, the engine holds off:
	// ErrBackingOff keeps the failure before it.)
	s.a.srv.Close()
	_, err = s.b.eng.ReadNow(ctx, s.onB.ID)
	if r := s.lastReading(t); r.Failure != msfp.ReadUnreachable {
		t.Errorf("unreachable: %v %+v", err, r)
	}
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); errors.Is(err, msfp.ErrBackingOff) && s.lastReading(t).Failure != msfp.ReadUnreachable {
		t.Errorf("backing off replaced the failure: %+v", s.lastReading(t))
	}
	for _, f := range msfp.ReadFailures {
		if !regexp.MustCompile(`^[a-z]+(-[a-z]+)*$`).MatchString(string(f)) {
			t.Errorf("not a closed code: %q", f)
		}
	}
}

// A signed refusal is refused, with its problem type.
func TestReadFailureRefused(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost()
	h.film("films", "movie/tmdb/1", "en")
	s := newSharing(t, h, msfp.Config{Limits: msfp.CallLimits{PeerRate: 0.001, PeerBurst: 8}}, msfp.Config{})
	var err error
	for range 10 {
		if _, err = s.b.eng.ReadNow(ctx, s.onB.ID); err != nil {
			break
		}
	}
	if !errors.Is(err, msfp.ErrRateLimited) {
		t.Fatalf("past A's limits: %v", err)
	}
	if r := s.lastReading(t); r.Failure != msfp.ReadRefused || r.Refusal != "rate-limited" {
		t.Errorf("refused: %+v", r)
	}
}

// What is kept of a peer stays within Config.MaxPeerTitles: a changes
// reading that would pass it fails, and the next reading is whole; a
// whole reading comes at least daily, so what gone never named is
// dropped; a whole list is staged in the store as it comes, and a
// reading that fails halfway changes nothing (MSFP Media listing 3.2).
func TestPeerTitlesBounded(t *testing.T) {
	ctx := context.Background()
	clock := newClock(time.Now().Unix())
	h := newFakeHost()
	h.film("films", "movie/tmdb/1", "en")
	h.film("films", "movie/tmdb/2", "en")
	s := newSharing(t, h, msfp.Config{Clock: clock}, msfp.Config{Clock: clock, MaxPeerTitles: 3})
	sinceOfLast := func() string {
		x := s.a.exchanges("titles")
		var in struct{ Since int64 }
		json.Unmarshal([]byte(x[len(x)-1].reqBody), &in)
		return strconv.FormatInt(in.Since, 10)
	}
	if got := keysOf(s.peerTitles(t)); len(got) != 2 {
		t.Fatalf("kept: %v", got)
	}
	// A hostile changes answer: titles never in a whole list, past the
	// bound, no gone.
	var whole struct{ Titles []map[string]any }
	json.Unmarshal([]byte(s.a.exchanges("titles")[0].resBody), &whole)
	title := func(key string) map[string]any {
		b, _ := json.Marshal(whole.Titles[0])
		var c map[string]any
		json.Unmarshal(b, &c)
		c["key"] = key
		return c
	}
	var forged atomic.Int32
	s.a.setRewrite(func(path string, _ http.Header, body []byte) ([]byte, bool) {
		if !strings.HasSuffix(path, "/titles") || forged.Load() == 0 {
			return nil, false
		}
		var a map[string]any
		json.Unmarshal(body, &a)
		if a["changes"] != true {
			return nil, false
		}
		a["titles"] = []any{title("movie/tmdb/100"), title("movie/tmdb/101")}
		out, _ := json.Marshal(a)
		return out, true
	})
	forged.Store(1)
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); !errors.Is(err, msfp.ErrUnreachable) {
		t.Errorf("a reading past the bound: %v", err)
	}
	if sinceOfLast() == "0" {
		t.Fatal("the reading wasn't of changes")
	}
	if got := keysOf(s.peerTitles(t)); len(got) > 3 {
		t.Errorf("kept past the bound: %v", got)
	}
	forged.Store(0)
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil {
		t.Fatal(err)
	}
	if sinceOfLast() != "0" {
		t.Error("the reading after the bound wasn't whole")
	}
	if got := keysOf(s.peerTitles(t)); len(got) != 2 {
		t.Errorf("after the whole reading: %v", got)
	}
	// Readings of changes, a day after the last whole one: whole.
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil || sinceOfLast() == "0" {
		t.Fatalf("a reading of changes: %v, since %s", err, sinceOfLast())
	}
	clock.Add(25 * time.Hour)
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err != nil || sinceOfLast() != "0" {
		t.Errorf("a day later: %v, since %s", err, sinceOfLast())
	}
	// A whole list of two pages whose second fails: nothing changes,
	// nothing stays staged.
	page := 0
	s.a.setRewrite(func(path string, hdr http.Header, body []byte) ([]byte, bool) {
		if !strings.HasSuffix(path, "/titles") {
			return nil, false
		}
		page++
		if page == 1 {
			var a map[string]any
			json.Unmarshal(body, &a)
			a["titles"], a["next"], a["changes"] = []any{title("movie/tmdb/300")}, "p2", false
			out, _ := json.Marshal(a)
			return out, true
		}
		hdr.Set("X-Test-Status", "500")
		return []byte(`{"type":"internal-error","title":"Internal error","status":500}`), true
	})
	clock.Add(25 * time.Hour)
	if _, err := s.b.eng.ReadNow(ctx, s.onB.ID); err == nil {
		t.Fatal("a reading whose second page failed")
	}
	if got := keysOf(s.peerTitles(t)); len(got) != 2 || slices.Contains(got, "movie/tmdb/300") {
		t.Errorf("after a whole reading failed halfway: %v", got)
	}
	s.b.store.Read(ctx, func(tx msfp.Tx) error {
		if n, _ := tx.(msfp.ReadingTx).CountPeerTitles(s.onB.ID); n != 2 {
			t.Errorf("%d titles counted", n)
		}
		return nil
	})
	if page != 2 {
		t.Errorf("%d pages asked", page)
	}
}
