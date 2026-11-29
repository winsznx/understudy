package probe

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Sample is one /proc reading for the heartbeat (PRD F6 AC4, 15.5).
type Sample struct {
	MemAvailableKB int64
	MemTotalKB     int64
	SwapUsedKB     int64
	Load1          float64
	// CPUPct is busy time across all CPUs since the previous Sample call,
	// 0 to 100. The first call has nothing to compare with and reports 0.
	CPUPct  float64
	FileNr  int64
	UptimeS int64
}

// ProcFS reads the handful of /proc files the heartbeat needs. An empty root
// disables it, so the helper builds and tests on machines without /proc.
type ProcFS struct {
	root string

	mu      sync.Mutex
	prevCPU *cpuTimes
}

// NewProcFS reads from root, for example "/proc" or a fixture directory.
func NewProcFS(root string) *ProcFS { return &ProcFS{root: root} }

// Disabled reports whether this ProcFS returns zeros without reading.
func (p *ProcFS) Disabled() bool { return p.root == "" }

// Sample reads every field it can. A file that can't be read or parsed
// leaves its fields at zero and is named in the joined error; the rest of
// the sample is still valid, because a partial heartbeat beats none.
func (p *ProcFS) Sample() (Sample, error) {
	var s Sample
	if p.Disabled() {
		return s, nil
	}
	var errs []error

	mem, err := p.meminfo()
	if err != nil {
		errs = append(errs, err)
	} else {
		s.MemAvailableKB = mem["MemAvailable"]
		s.MemTotalKB = mem["MemTotal"]
		if used := mem["SwapTotal"] - mem["SwapFree"]; used > 0 {
			s.SwapUsedKB = used
		}
	}

	if f, err := p.firstField("loadavg"); err != nil {
		errs = append(errs, err)
	} else if s.Load1, err = strconv.ParseFloat(f, 64); err != nil {
		errs = append(errs, fmt.Errorf("loadavg: %w", err))
	}

	if f, err := p.firstField("sys/fs/file-nr"); err != nil {
		errs = append(errs, err)
	} else if s.FileNr, err = strconv.ParseInt(f, 10, 64); err != nil {
		errs = append(errs, fmt.Errorf("file-nr: %w", err))
	}

	if f, err := p.firstField("uptime"); err != nil {
		errs = append(errs, err)
	} else if up, err := strconv.ParseFloat(f, 64); err != nil {
		errs = append(errs, fmt.Errorf("uptime: %w", err))
	} else {
		s.UptimeS = int64(up)
	}

	if pct, err := p.cpuPct(); err != nil {
		errs = append(errs, err)
	} else {
		s.CPUPct = pct
	}

	return s, errors.Join(errs...)
}

// Mem returns MemAvailable and MemTotal in KiB. It is the cheap read the
// memory-pressure watch does every second.
func (p *ProcFS) Mem() (availKB, totalKB int64, err error) {
	if p.Disabled() {
		return 0, 0, nil
	}
	mem, err := p.meminfo()
	if err != nil {
		return 0, 0, err
	}
	return mem["MemAvailable"], mem["MemTotal"], nil
}

func (p *ProcFS) read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(p.root, name))
}

func (p *ProcFS) firstField(name string) (string, error) {
	b, err := p.read(name)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return "", fmt.Errorf("%s: empty", name)
	}
	return fields[0], nil
}

var meminfoKeys = map[string]bool{"MemTotal": true, "MemAvailable": true, "SwapTotal": true, "SwapFree": true}

func (p *ProcFS) meminfo() (map[string]int64, error) {
	b, err := p.read("meminfo")
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(meminfoKeys))
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || !meminfoKeys[key] {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("meminfo %s: %w", key, err)
		}
		out[key] = n
	}
	if _, ok := out["MemTotal"]; !ok {
		return nil, errors.New("meminfo: no MemTotal")
	}
	return out, nil
}

type cpuTimes struct {
	total uint64
	idle  uint64
}

func (p *ProcFS) cpuPct() (float64, error) {
	cur, err := p.cpuTimes()
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	prev := p.prevCPU
	p.prevCPU = &cur
	if prev == nil || cur.total <= prev.total {
		return 0, nil
	}
	dTotal := cur.total - prev.total
	dIdle := cur.idle - prev.idle
	if cur.idle < prev.idle || dIdle > dTotal {
		return 0, nil
	}
	return 100 * float64(dTotal-dIdle) / float64(dTotal), nil
}

// cpuTimes reads the aggregate "cpu" line. guest and guest_nice are left
// out of the total because the kernel already counts them in user and nice.
func (p *ProcFS) cpuTimes() (cpuTimes, error) {
	b, err := p.read("stat")
	if err != nil {
		return cpuTimes{}, err
	}
	line, _, _ := bytes.Cut(b, []byte("\n"))
	fields := strings.Fields(string(line))
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTimes{}, errors.New("stat: no aggregate cpu line")
	}
	var vals [8]uint64
	for i := 0; i < len(vals) && i+1 < len(fields); i++ {
		n, err := strconv.ParseUint(fields[i+1], 10, 64)
		if err != nil {
			return cpuTimes{}, fmt.Errorf("stat: %w", err)
		}
		vals[i] = n
	}
	var t cpuTimes
	for _, v := range vals {
		t.total += v
	}
	t.idle = vals[3] + vals[4]
	return t, nil
}
