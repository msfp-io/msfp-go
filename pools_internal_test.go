package msfp

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/msfp-io/msfp-go/wire"
)

// The owner's decisions 21 to 23 of 2026-11-29 (MSFP playback 5, groups
// 9, music 5.1), the same cases as msfp-dotnet's PoolsTests.

func countingEngine() *Engine { return &Engine{cfg: Config{Clock: systemClock{}}} }

// With audioStreams, an audio playback counts there only, never in
// streams; a video one in streams only. Absent, audio counts in streams.
func TestAudioCountedApart(t *testing.T) {
	e := countingEngine()
	apart := Limits{Streams: 1, Transcodes: 1, Audio: true, AudioStreams: 1, AudioTranscodes: 1}
	if _, err := e.admitIn("apart", apart, wire.PurposePlay, true, "transcode", nil); err != nil {
		t.Fatalf("a track: %v", err)
	}
	// The film still has its stream and its transcode: the track took
	// neither.
	if _, err := e.admitIn("apart", apart, wire.PurposePlay, false, "transcode", nil); err != nil {
		t.Errorf("a film beside a track: %v", err)
	}
	if _, err := e.admitIn("apart", apart, wire.PurposePlay, true, "direct", nil); !errors.Is(err, ErrStreamLimitReached) {
		t.Errorf("a second track: %v", err)
	}
	if _, err := e.admitIn("apart", apart, wire.PurposePlay, false, "direct", nil); !errors.Is(err, ErrStreamLimitReached) {
		t.Errorf("a second film: %v", err)
	}
	// Without audioStreams, a track counts in streams.
	together := Limits{Streams: 1, Transcodes: 1}
	if _, err := e.admitIn("together", together, wire.PurposePlay, true, "direct", nil); err != nil {
		t.Fatalf("a track in streams: %v", err)
	}
	if _, err := e.admitIn("together", together, wire.PurposePlay, false, "direct", nil); !errors.Is(err, ErrStreamLimitReached) {
		t.Errorf("a film after a track in streams: %v", err)
	}
}

// audioStreams 0 refuses music whatever streams says; streams 0 refuses
// no music then.
func TestAudioStreamsZeroRefusesMusic(t *testing.T) {
	e := countingEngine()
	p := &PeerRecord{Limits: Limits{Streams: 5, Transcodes: 5, Audio: true, AudioStreams: 0}}
	if room, open := e.poolRoom(p, wire.PurposePlay, true, nil); room || open {
		t.Errorf("music with audioStreams 0: room %v, open %v", room, open)
	}
	if _, err := e.admitPools(p, wire.PurposePlay, true, "direct", nil); !errors.Is(err, ErrStreamLimitReached) {
		t.Errorf("music admitted with audioStreams 0: %v", err)
	}
	if _, err := e.admitPools(p, wire.PurposePlay, false, "direct", nil); err != nil {
		t.Errorf("a film: %v", err)
	}
	q := &PeerRecord{Limits: Limits{Streams: 0, Audio: true, AudioStreams: 1}}
	if _, err := e.admitPools(q, wire.PurposePlay, true, "direct", nil); err != nil {
		t.Errorf("music with streams 0 and audioStreams 1: %v", err)
	}
	// A group's pool keeps audio apart too: a pool with audioStreams 0
	// lends music nothing, the next one takes it.
	r := &PeerRecord{NotByHand: true, Pools: []GroupPool{
		{Group: "g1", Limits: Limits{Streams: 5, Audio: true, AudioStreams: 0}},
		{Group: "g2", Limits: Limits{Streams: 0, Audio: true, AudioStreams: 1}},
	}}
	s, err := e.admitPools(r, wire.PurposePlay, true, "direct", nil)
	if err != nil || s.pool != "group:g2" || !s.audio {
		t.Errorf("music through the groups: %+v, %v", s, err)
	}
}

// The most generous limits: the largest value of each member, a 0 that
// means no limit (bitrateKbps, downloadKbps, downloadsPerDay among the
// relations that allow downloads) the largest.
func TestMostGenerousZeroMeansNone(t *testing.T) {
	a := Limits{Streams: 1, Transcodes: 1, BitrateKbps: 0, Downloads: 1, DownloadsPerDay: 3, DownloadKbps: 8000}
	b := Limits{Streams: 3, Transcodes: 0, BitrateKbps: 20000, Downloads: 2, DownloadsPerDay: 0, DownloadKbps: 0, ScansPerDay: 2}
	want := Limits{Streams: 3, Transcodes: 1, BitrateKbps: 0, Downloads: 2, DownloadsPerDay: 0, DownloadKbps: 0, ScansPerDay: 2}
	for _, p := range []*PeerRecord{
		{Limits: a, Pools: []GroupPool{{Group: "g", Limits: b}}},
		{Limits: b, Pools: []GroupPool{{Group: "g", Limits: a}}},
	} {
		if got := generous(p); got != want {
			t.Errorf("got %+v\nwant %+v", got, want)
		}
	}
	// A daily cap of 0 from a relation with no downloads at all lends
	// nothing.
	c := Limits{Downloads: 0, DownloadsPerDay: 0}
	d := Limits{Downloads: 1, DownloadsPerDay: 4}
	if got := generous(&PeerRecord{Limits: c, Pools: []GroupPool{{Group: "g", Limits: d}}}); got.DownloadsPerDay != 4 {
		t.Errorf("a daily cap with no downloads: %+v", got)
	}
}

// Pools are tried oldest group first, in the order this server made or
// joined them, whatever the link's order; the first with room takes the
// playback.
func TestPoolsOldestFirst(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	byID := map[string]GroupRecord{
		"new":    {ID: "new", Since: t0.Add(2 * time.Hour), Pool: Limits{Streams: 1}},
		"old":    {ID: "old", Since: t0, Pool: Limits{Streams: 1}},
		"middle": {ID: "middle", Since: t0.Add(time.Hour), Pool: Limits{Streams: 1}},
		"kept":   {ID: "kept", Pool: Limits{Streams: 1}}, // a former version's: no Since, the oldest
	}
	got := linkPools([]string{"new", "gone", "middle", "old", "kept"}, byID)
	var order []string
	for _, p := range got {
		order = append(order, p.Group)
	}
	if want := []string{"kept", "old", "middle", "new"}; !slices.Equal(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
	e := countingEngine()
	p := &PeerRecord{NotByHand: true, Pools: got}
	for _, want := range []string{"group:kept", "group:old", "group:middle", "group:new"} {
		s, err := e.admitPools(p, wire.PurposePlay, false, "direct", nil)
		if err != nil || s.pool != want {
			t.Errorf("admitted in %+v (%v), want %s", s, err, want)
		}
	}
	if _, err := e.admitPools(p, wire.PurposePlay, false, "direct", nil); !errors.Is(err, ErrStreamLimitReached) {
		t.Errorf("all full: %v", err)
	}
	// Groups of the same age keep the link's order.
	tie := map[string]GroupRecord{
		"b": {ID: "b", Since: t0, Pool: Limits{Streams: 1}},
		"a": {ID: "a", Since: t0, Pool: Limits{Streams: 1}},
	}
	order = nil
	for _, p := range linkPools([]string{"b", "a"}, tie) {
		order = append(order, p.Group)
	}
	if want := []string{"b", "a"}; !slices.Equal(order, want) {
		t.Errorf("same age: order %v, want %v", order, want)
	}
	// The link's own limits come before any pool: on an engine of its
	// own, where both its limits and a group's pool have room, the first
	// play takes its own limits, the next the pool.
	f := countingEngine()
	q := &PeerRecord{ID: "q", Limits: Limits{Streams: 1}, Pools: []GroupPool{{Group: "fresh", Limits: Limits{Streams: 1}}}}
	for _, want := range []string{"q", "group:fresh"} {
		if s, err := f.admitPools(q, wire.PurposePlay, false, "direct", nil); err != nil || s.pool != want {
			t.Errorf("admitted in %+v (%v), want %s", s, err, want)
		}
	}
}
