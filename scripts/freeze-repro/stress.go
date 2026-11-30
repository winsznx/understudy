package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/tasks"
)

// stressConfig follows the 2026-11-13 forum report: free memory runs out
// while several threads write and fsync, and the disk stops completing
// writes. Trial T1 runs it as is; T3 adds a low memory limit first.
type stressConfig struct {
	home        string
	writers     int
	chunk       int
	memStep     int
	memReserve  int64
	seqInterval time.Duration
	duration    time.Duration
}

// runStress fills memory and hammers the disk until duration passes or the
// process is killed. It never returns early on write errors: a stalled or
// read-only disk is exactly the condition under test.
func runStress(ctx context.Context, cfg stressConfig) error {
	proof := filepath.Join(cfg.home, "proof")
	if err := os.MkdirAll(proof, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.duration)
	defer cancel()
	release := holdAwake(ctx)
	defer release()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		seqWriter(ctx, filepath.Join(proof, "seq.log"), cfg.seqInterval)
	}()
	for i := 0; i < cfg.writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			fsyncWriter(ctx, filepath.Join(proof, fmt.Sprintf("load-%d.bin", i)), cfg.chunk)
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		fillMemory(ctx, cfg.memStep, cfg.memReserve)
	}()
	wg.Wait()
	return nil
}

// seqWriter appends an increasing number every interval and fsyncs, so the
// trial can count how many writes were lost: the last number restored on the
// standby versus the last number written.
func seqWriter(ctx context.Context, path string, every time.Duration) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "seq writer:", err)
		return
	}
	defer f.Close()
	t := time.NewTicker(every)
	defer t.Stop()
	for n := 1; ; n++ {
		line := strconv.Itoa(n) + " " + time.Now().UTC().Format(time.RFC3339Nano) + "\n"
		if _, err := f.WriteString(line); err == nil {
			_ = f.Sync()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func fsyncWriter(ctx context.Context, path string, chunk int) {
	buf := make([]byte, chunk)
	_, _ = rand.Read(buf)
	for ctx.Err() == nil {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		for i := 0; i < 64 && ctx.Err() == nil; i++ {
			if _, err := f.Write(buf); err != nil {
				break
			}
			_ = f.Sync()
		}
		f.Close()
	}
}

// fillMemory allocates and touches memory until MemAvailable is below
// reserve, then keeps it there, touching pages so they stay resident.
func fillMemory(ctx context.Context, step int, reserve int64) {
	var held [][]byte
	for ctx.Err() == nil {
		avail := memAvailable()
		if avail < 0 || avail > reserve {
			b := make([]byte, step)
			for i := 0; i < len(b); i += os.Getpagesize() {
				b[i] = 1
			}
			held = append(held, b)
			continue
		}
		for _, b := range held {
			for i := 0; i < len(b); i += os.Getpagesize() * 16 {
				b[i]++
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	runtime.KeepAlive(held)
}

func memAvailable() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return -1
	}
	var kb int64
	for _, line := range strings.Split(string(data), "\n") {
		if n, ok := parseMemLine(line, "MemAvailable:"); ok {
			kb = n
			break
		}
	}
	return kb * 1024
}

func parseMemLine(line, key string) (int64, bool) {
	if !strings.HasPrefix(line, key) {
		return 0, false
	}
	var n int64
	_, err := fmt.Sscanf(line[len(key):], "%d", &n)
	return n, err == nil
}

// holdAwake keeps the Sprite running the way a console or coding-agent
// session would. Without it the Sprite pauses as soon as the command that
// started the workload returns, and the workload pauses with it (seen live
// on 2026-11-30). The hold is renewed each minute; once the Sprite freezes
// it can't be renewed and expires on its own.
func holdAwake(ctx context.Context) func() {
	tc := tasks.New("")
	_ = tc.Hold(ctx, "freeze-repro", 3*time.Minute)
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				_ = tc.Hold(ctx, "freeze-repro", 3*time.Minute)
			}
		}
	}()
	return func() {
		close(done)
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tc.Release(rctx, "freeze-repro")
	}
}
