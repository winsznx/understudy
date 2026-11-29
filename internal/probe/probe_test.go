package probe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

func writeFixture(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const meminfoFixture = `MemTotal:        8388608 kB
MemFree:          102400 kB
MemAvailable:     204800 kB
Buffers:           10240 kB
SwapCached:            0 kB
SwapTotal:       2097152 kB
SwapFree:        1048576 kB
`

func procFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "meminfo", meminfoFixture)
	writeFixture(t, root, "loadavg", "7.90 3.10 1.05 4/312 9981\n")
	writeFixture(t, root, "sys/fs/file-nr", "4096\t0\t9223372036854775807\n")
	writeFixture(t, root, "uptime", "2710.42 10000.00\n")
	writeFixture(t, root, "stat", "cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 100 0 100 800 0 0 0 0 0 0\nintr 1\n")
	return root
}

func TestProcSample(t *testing.T) {
	root := procFixture(t)
	p := NewProcFS(root)

	s, err := p.Sample()
	if err != nil {
		t.Fatalf("Sample: %v", err)
	}
	want := Sample{
		MemAvailableKB: 204800,
		MemTotalKB:     8388608,
		SwapUsedKB:     1048576,
		Load1:          7.9,
		CPUPct:         0,
		FileNr:         4096,
		UptimeS:        2710,
	}
	if s != want {
		t.Fatalf("first sample = %+v, want %+v", s, want)
	}

	// 1000 more jiffies, 250 of them idle or iowait: 75% busy.
	writeFixture(t, root, "stat", "cpu  850 0 100 1000 50 0 0 0 40 0\n")
	s, err = p.Sample()
	if err != nil {
		t.Fatalf("Sample: %v", err)
	}
	if s.CPUPct != 75 {
		t.Fatalf("CPUPct = %v, want 75", s.CPUPct)
	}
}

func TestProcSamplePartialFailure(t *testing.T) {
	root := procFixture(t)
	if err := os.Remove(filepath.Join(root, "loadavg")); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, "uptime", "garbage\n")

	s, err := NewProcFS(root).Sample()
	if err == nil {
		t.Fatal("want an error naming the broken files")
	}
	if !strings.Contains(err.Error(), "loadavg") || !strings.Contains(err.Error(), "uptime") {
		t.Fatalf("error %q should name loadavg and uptime", err)
	}
	if s.MemTotalKB != 8388608 || s.FileNr != 4096 {
		t.Fatalf("readable fields lost: %+v", s)
	}
	if s.Load1 != 0 || s.UptimeS != 0 {
		t.Fatalf("broken fields should be zero: %+v", s)
	}
}

func TestProcSwapNeverNegative(t *testing.T) {
	root := procFixture(t)
	writeFixture(t, root, "meminfo", "MemTotal: 100 kB\nMemAvailable: 50 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	s, err := NewProcFS(root).Sample()
	if err != nil {
		t.Fatal(err)
	}
	if s.SwapUsedKB != 0 {
		t.Fatalf("SwapUsedKB = %d", s.SwapUsedKB)
	}
}

func TestProcDisabled(t *testing.T) {
	p := NewProcFS("")
	s, err := p.Sample()
	if err != nil || s != (Sample{}) {
		t.Fatalf("disabled Sample = %+v, %v", s, err)
	}
	a, tot, err := p.Mem()
	if err != nil || a != 0 || tot != 0 {
		t.Fatalf("disabled Mem = %d, %d, %v", a, tot, err)
	}
}

func TestPressureDetector(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	const total = 1000

	tests := []struct {
		name  string
		avail []int64
		want  []bool
	}{
		{"healthy", []int64{500, 500, 500, 500, 500, 500, 500}, []bool{false, false, false, false, false, false, false}},
		{"low for 5 s fires once", []int64{20, 20, 20, 20, 20, 20, 20, 20}, []bool{false, false, false, false, false, true, false, false}},
		{"recovery resets the episode", []int64{20, 20, 20, 20, 30, 20, 20, 20, 20, 20, 20}, []bool{false, false, false, false, false, false, false, false, false, false, true}},
		{"second episode fires again", []int64{20, 20, 20, 20, 20, 20, 500, 20, 20, 20, 20, 20, 20}, []bool{false, false, false, false, false, true, false, false, false, false, false, false, true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := PressureDetector{Ratio: 0.03, For: 5 * time.Second}
			for i, a := range tc.avail {
				if got := d.Observe(at(i), a, total); got != tc.want[i] {
					t.Fatalf("second %d: Observe(%d) = %v, want %v", i, a, got, tc.want[i])
				}
			}
		})
	}

	d := PressureDetector{Ratio: 0.03, For: 0}
	if d.Observe(t0, 0, 0) {
		t.Fatal("unknown total must never count as pressure")
	}
}

func TestMemoryPressureAlarm(t *testing.T) {
	root := procFixture(t)
	writeFixture(t, root, "meminfo", "MemTotal: 1000 kB\nMemAvailable: 10 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")

	p := New(Config{
		Home:           t.TempDir(),
		ProcRoot:       root,
		MemEvery:       5 * time.Millisecond,
		MemPressureFor: 30 * time.Millisecond,
		WriteEvery:     time.Hour,
		StallAfter:     time.Hour,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)

	select {
	case a := <-p.Alarms():
		if a.Kind != proto.AlarmMemoryPressure {
			t.Fatalf("alarm = %+v", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no memory_pressure alarm")
	}
	select {
	case a := <-p.Alarms():
		t.Fatalf("second alarm in the same episode: %+v", a)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestWriteProbeWritesAndTimes(t *testing.T) {
	home := t.TempDir()
	p := New(Config{Home: home, WriteEvery: 10 * time.Millisecond, StallAfter: time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.write.Run(ctx)

	path := filepath.Join(home, ".understudy", "probe")
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := os.ReadFile(path)
		if err == nil && len(b) == ProbeWriteSize {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe file not written: %v (len %d)", err, len(b))
		}
		time.Sleep(5 * time.Millisecond)
	}
	for p.WriteStatus().Last == 0 {
		if time.Now().After(deadline) {
			t.Fatal("latency never recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st := p.WriteStatus(); st.Err != nil {
		t.Fatalf("Err = %v", st.Err)
	}
}

func TestWriteProbeStall(t *testing.T) {
	p := New(Config{Home: t.TempDir(), WriteEvery: 5 * time.Millisecond, StallAfter: 40 * time.Millisecond})

	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	p.write.write = func(string, []byte) error {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			<-release
			return errors.New("read-only file system")
		}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { p.write.Run(ctx); close(done) }()

	var a Alarm
	select {
	case a = <-p.Alarms():
	case <-time.After(5 * time.Second):
		t.Fatal("no writes_stalled alarm")
	}
	if a.Kind != proto.AlarmWritesStalled || a.PendingMs < 40 {
		t.Fatalf("alarm = %+v", a)
	}
	if st := p.WriteStatus(); st.Pending < 40*time.Millisecond {
		t.Fatalf("Pending = %v while stalled", st.Pending)
	}

	// Ticks keep coming while stalled; none may start a second write or a
	// second alarm.
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	if calls != 1 {
		t.Fatalf("%d writes started during a stall, want 1", calls)
	}
	mu.Unlock()
	select {
	case extra := <-p.Alarms():
		t.Fatalf("second alarm for one stall: %+v", extra)
	default:
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := p.WriteStatus()
		mu.Lock()
		n := calls
		mu.Unlock()
		if n > 1 && st.Pending < 40*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe did not recover: %+v, calls %d", st, n)
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	<-done
}

func TestCountSessions(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ptmx", "0", "3", "17"} {
		writeFixture(t, dir, name, "")
	}
	n, err := CountSessions(dir)
	if err != nil || n != 3 {
		t.Fatalf("CountSessions = %d, %v; want 3", n, err)
	}
	n, err = CountSessions(filepath.Join(dir, "missing"))
	if err != nil || n != 0 {
		t.Fatalf("missing dir = %d, %v; want 0, nil", n, err)
	}
}

func TestStorageDriver(t *testing.T) {
	t.Setenv("SPRITE_STORAGE_DRIVER", "")
	if got := StorageDriver(); got != "unknown" {
		t.Fatalf("unset = %q", got)
	}
	t.Setenv("SPRITE_STORAGE_DRIVER", "sbd")
	if got := StorageDriver(); got != "sbd" {
		t.Fatalf("set = %q", got)
	}
}
