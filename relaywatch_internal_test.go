package msfp

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

// A peer's body read under watch (watchedBody): a read of media waiting
// for the peer past its idle limit is cut, a small read coming slower
// than its rate after its grace is cut, and a body read at once is never.
func TestWatchedBody(t *testing.T) {
	cutWithin := func(name string, body io.Reader, idle time.Duration, rate int64, grace time.Duration, within time.Duration) {
		t.Helper()
		cut := make(chan struct{})
		r, stop := watch(body, func() { close(cut) }, idle, rate, grace)
		defer stop()
		go io.Copy(io.Discard, r)
		select {
		case <-cut:
		case <-time.After(within):
			t.Errorf("%s: not cut", name)
		}
	}
	// A peer that sends nothing after its headers.
	pr, pw := io.Pipe()
	defer pw.Close()
	cutWithin("media waiting", pr, 40*time.Millisecond, 0, 0, time.Second)
	// One byte every 20 ms: far below 64 KiB a second.
	sr, sw := io.Pipe()
	go func() {
		for range 200 {
			if _, err := sw.Write([]byte{'x'}); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		sw.Close()
	}()
	defer sw.CloseWithError(errors.New("done"))
	cutWithin("a slow small read", sr, 0, 64<<10, 50*time.Millisecond, 2*time.Second)
	// A body read at once, then held a while after its end: never cut.
	cut := false
	r, stop := watch(bytes.NewReader(make([]byte, 1000)), func() { cut = true }, 20*time.Millisecond, 64<<10, 20*time.Millisecond)
	io.Copy(io.Discard, r)
	time.Sleep(150 * time.Millisecond)
	stop()
	if cut {
		t.Error("a body read at once was cut")
	}
}
