package probe

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// WriteStatus is the write probe's view for the heartbeat's write_probe field.
type WriteStatus struct {
	// Last is the duration of the most recent completed write and fsync.
	Last time.Duration
	// Pending is how long the write in flight has been running, or zero.
	Pending time.Duration
	// Err is the most recent write's error. A read-only root filesystem shows
	// up here rather than as a stall.
	Err error
}

// WriteProbe writes ProbeWriteSize bytes and fsyncs them on a schedule. At
// most one write is ever in flight: a write stuck in the kernel keeps its
// goroutine, and starting more would only pile up blocked goroutines on a
// Sprite that is already in trouble.
type WriteProbe struct {
	path       string
	every      time.Duration
	stallAfter time.Duration
	alarms     chan<- Alarm
	write      func(path string, data []byte) error

	mu           sync.Mutex
	last         time.Duration
	lastErr      error
	pendingSince time.Time
}

func newWriteProbe(path string, every, stallAfter time.Duration, alarms chan<- Alarm) *WriteProbe {
	return &WriteProbe{
		path:       path,
		every:      every,
		stallAfter: stallAfter,
		alarms:     alarms,
		write:      writeAndSync,
	}
}

// Status is safe to call from any goroutine and never touches the disk.
func (w *WriteProbe) Status() WriteStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := WriteStatus{Last: w.last, Err: w.lastErr}
	if !w.pendingSince.IsZero() {
		s.Pending = time.Since(w.pendingSince)
	}
	return s
}

// Run writes once immediately, then every interval, until ctx is done.
func (w *WriteProbe) Run(ctx context.Context) {
	ticker := time.NewTicker(w.every)
	defer ticker.Stop()

	var (
		done   chan error
		stall  *time.Timer
		stallC <-chan time.Time
	)
	defer func() {
		if stall != nil {
			stall.Stop()
		}
	}()
	start := func() {
		w.mu.Lock()
		w.pendingSince = time.Now()
		w.mu.Unlock()
		// Capacity 1 lets the writer finish and exit even after Run returns.
		done = make(chan error, 1)
		go func(done chan<- error) { done <- w.write(w.path, probeData) }(done)
		stall = time.NewTimer(w.stallAfter)
		stallC = stall.C
	}

	start()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if done == nil {
				start()
			}
		case err := <-done:
			w.mu.Lock()
			w.last = time.Since(w.pendingSince)
			w.lastErr = err
			w.pendingSince = time.Time{}
			w.mu.Unlock()
			done = nil
			if stall != nil {
				stall.Stop()
			}
			stall, stallC = nil, nil
		case now := <-stallC:
			stall, stallC = nil, nil
			send(w.alarms, Alarm{
				Kind:      proto.AlarmWritesStalled,
				PendingMs: w.Status().Pending.Milliseconds(),
				At:        now,
			})
		}
	}
}

var probeData = bytes.Repeat([]byte("understudy write probe\n"), ProbeWriteSize/23+1)[:ProbeWriteSize]

// writeAndSync does every step that can block on the disk, including the
// mkdir, so the whole thing stays inside the probe's goroutine.
func writeAndSync(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
