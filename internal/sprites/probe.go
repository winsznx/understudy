package sprites

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// ProbeKind names one F7 AC2 probe.
type ProbeKind string

const (
	ProbeGet         ProbeKind = "get"
	ProbeExec        ProbeKind = "exec"
	ProbeCheckpoints ProbeKind = "checkpoints"
)

// Probe timeouts from F7 AC2.
const (
	ProbeGetTimeout         = 10 * time.Second
	ProbeExecTimeout        = 20 * time.Second
	ProbeCheckpointsTimeout = 10 * time.Second
)

// ProbeResult is one probe's outcome. Error is the provider's text or the
// transport error, word for word, for the board and the support report.
type ProbeResult struct {
	Kind    ProbeKind
	OK      bool
	At      time.Time
	Elapsed time.Duration
	Status  int
	Error   string
	// Sprite is set by the get probe when it succeeds.
	Sprite *Sprite
	// ExitCode is set by the exec probe on HTTP 200.
	ExitCode int
}

// Probes never retry: a retry would hide how long a frozen Sprite takes to
// fail, and the decision loop already repeats probes every 15 s.
const probeAttempts = 1

// ProbeGet runs GET /v1/sprites/{name} with a 10 s limit.
func (c *Client) ProbeGet(ctx context.Context, name string) ProbeResult {
	start := time.Now()
	s, err := c.get(ctx, name, ProbeGetTimeout, probeAttempts)
	r := ProbeResult{Kind: ProbeGet, At: start, Elapsed: time.Since(start)}
	if err != nil {
		fillErr(&r, err)
		return r
	}
	r.OK, r.Status, r.Sprite = true, http.StatusOK, s
	return r
}

// ProbeExec runs `true` with a 20 s limit. It passes only on HTTP 200 with
// exit code 0 or no exit code in the body, since HTTP exec framing is
// unverified (V-7).
func (c *Client) ProbeExec(ctx context.Context, name string) ProbeResult {
	start := time.Now()
	res, err := c.Exec(ctx, name, ExecRequest{Cmd: []string{"true"}, Timeout: ProbeExecTimeout, Attempts: probeAttempts})
	r := ProbeResult{Kind: ProbeExec, At: start, Elapsed: time.Since(start), ExitCode: ExitUnknown}
	if err != nil {
		fillErr(&r, err)
		return r
	}
	r.Status, r.ExitCode = res.Status, res.ExitCode
	switch {
	case res.Status != http.StatusOK:
		r.Error = fmt.Sprintf("%d %s: %s", res.Status, http.StatusText(res.Status), strings.TrimSpace(string(res.Raw)))
	case res.ExitCode != 0 && res.ExitCode != ExitUnknown:
		r.Error = fmt.Sprintf("exit code %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	default:
		r.OK = true
	}
	return r
}

// ProbeCheckpoints runs GET /v1/sprites/{name}/checkpoints with a 10 s
// limit; it has been seen to hang on frozen Sprites (forum thread 27137).
func (c *Client) ProbeCheckpoints(ctx context.Context, name string) ProbeResult {
	start := time.Now()
	_, err := c.listCheckpoints(ctx, name, ProbeCheckpointsTimeout, probeAttempts)
	r := ProbeResult{Kind: ProbeCheckpoints, At: start, Elapsed: time.Since(start)}
	if err != nil {
		fillErr(&r, err)
		return r
	}
	r.OK, r.Status = true, http.StatusOK
	return r
}

func fillErr(r *ProbeResult, err error) {
	var ge *gateway.Error
	if errors.As(err, &ge) {
		r.Status = ge.Status
		if ge.Err != nil {
			r.Error = ge.Err.Error()
			return
		}
		r.Error = fmt.Sprintf("%d %s", ge.Status, http.StatusText(ge.Status))
		if body := strings.TrimSpace(ge.Body); body != "" {
			r.Error += ": " + body
		}
		return
	}
	r.Error = err.Error()
}
