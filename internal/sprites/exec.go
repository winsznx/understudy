package sprites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// MaxExecStdin is the API's stdin limit for POST exec.
const MaxExecStdin = 10 << 20

// ExitUnknown is ExecResult.ExitCode when the response didn't carry one.
const ExitUnknown = -1

// Framing names how an exec response body was read (V-7).
type Framing string

const (
	FramingBinary Framing = "binary"
	FramingNDJSON Framing = "ndjson"
	FramingRaw    Framing = "raw"
)

// ExecRequest is one non-TTY command.
type ExecRequest struct {
	// Cmd is the command and its arguments, sent as repeated cmd params.
	Cmd []string
	Dir string
	// Env entries are KEY=VALUE.
	Env []string
	// Stdin, when non-nil, is sent as the body with stdin=true.
	Stdin []byte
	// Timeout is the whole call's limit; the API has no timeout parameter.
	// Zero uses the gateway default.
	Timeout time.Duration
	// Attempts defaults to 1: a command may have side effects, so a retry
	// after a lost response could run it twice. Set higher only for commands
	// that are safe to repeat.
	Attempts int
}

// ExecResult is a finished command.
type ExecResult struct {
	Status   int
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Framing  Framing
	// Raw is the response body exactly as received.
	Raw     []byte
	Elapsed time.Duration
}

// Exec runs a command with POST /v1/sprites/{name}/exec. A non-2xx response
// is a *gateway.Error holding the verbatim body. A 2xx response is always
// returned with Raw set, whatever the exit code.
func (c *Client) Exec(ctx context.Context, name string, req ExecRequest) (*ExecResult, error) {
	if len(req.Cmd) == 0 {
		return nil, errors.New("exec: no command")
	}
	if len(req.Stdin) > MaxExecStdin {
		return nil, fmt.Errorf("exec: stdin is %d bytes, over the API's %d-byte limit", len(req.Stdin), MaxExecStdin)
	}
	q := url.Values{"cmd": req.Cmd}
	if req.Dir != "" {
		q.Set("dir", req.Dir)
	}
	if len(req.Env) > 0 {
		q["env"] = req.Env
	}
	greq := gateway.Request{
		Method:   http.MethodPost,
		Path:     spritePath(name) + "/exec",
		Query:    q,
		Timeout:  req.Timeout,
		Attempts: req.Attempts,
	}
	if greq.Attempts == 0 {
		greq.Attempts = 1
	}
	if req.Stdin != nil {
		q.Set("stdin", "true")
		greq.Body = req.Stdin
		greq.Header = http.Header{"Content-Type": {"application/octet-stream"}}
	}
	start := time.Now()
	resp, err := c.gw.Do(ctx, role, greq)
	elapsed := time.Since(start)
	if err != nil {
		return nil, err
	}
	out := ParseExecOutput(resp.Body, resp.Header)
	return &ExecResult{
		Status:   resp.Status,
		Stdout:   out.Stdout,
		Stderr:   out.Stderr,
		ExitCode: out.ExitCode,
		Framing:  out.Framing,
		Raw:      resp.Body,
		Elapsed:  elapsed,
	}, nil
}

// ExecOutput is a parsed exec response body.
type ExecOutput struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Framing  Framing
	// Error is an error event's text from an NDJSON body.
	Error string
}

// Frame type bytes, the same as the WebSocket exec protocol.
const (
	frameStdout = 0x01
	frameStderr = 0x02
	frameExit   = 0x03
)

// ParseExecOutput reads an exec response body. HTTP exec framing is
// undocumented (V-7), so it accepts three shapes:
//
//   - binary: WebSocket-style frames concatenated, each starting with a type
//     byte (0x01 stdout, 0x02 stderr, 0x03 exit + one code byte). With no
//     length field, a type byte switches the stream until the next one;
//     output that itself contains 0x01-0x03 would be misattributed, which
//     is rare for text and acceptable for probes and restore steps.
//   - ndjson: one JSON event per line with "type" stdout/stderr/exit/error.
//   - raw: the body is stdout. The exit code comes from an X-Exit-Code
//     header if present, else ExitUnknown.
func ParseExecOutput(body []byte, h http.Header) ExecOutput {
	ct, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	if ct == "application/x-ndjson" || ct == "application/jsonl" {
		if out, ok := parseExecNDJSON(body); ok {
			return out
		}
	}
	if len(body) > 0 && body[0] >= frameStdout && body[0] <= frameExit {
		return parseExecFrames(body)
	}
	if out, ok := parseExecNDJSON(body); ok {
		return out
	}
	out := ExecOutput{Stdout: body, ExitCode: ExitUnknown, Framing: FramingRaw}
	if code, ok := headerExit(h); ok {
		out.ExitCode = code
	}
	return out
}

func headerExit(h http.Header) (int, bool) {
	for _, k := range []string{"X-Exit-Code", "Exit-Code"} {
		if v := strings.TrimSpace(h.Get(k)); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

func parseExecFrames(body []byte) ExecOutput {
	out := ExecOutput{ExitCode: ExitUnknown, Framing: FramingBinary}
	var stdout, stderr bytes.Buffer
	cur := &stdout
	for i := 0; i < len(body); i++ {
		switch b := body[i]; b {
		case frameStdout:
			cur = &stdout
		case frameStderr:
			cur = &stderr
		case frameExit:
			if i+1 < len(body) {
				out.ExitCode = int(body[i+1])
				i++
			}
			cur = &stdout
		default:
			cur.WriteByte(b)
		}
	}
	out.Stdout, out.Stderr = stdout.Bytes(), stderr.Bytes()
	return out
}

type execEvent struct {
	Type     string          `json:"type"`
	Data     json.RawMessage `json:"data"`
	ExitCode *int            `json:"exit_code"`
	Code     *int            `json:"code"`
	Error    string          `json:"error"`
	Message  string          `json:"message"`
}

var execEventTypes = map[string]bool{
	"stdout": true, "stderr": true, "exit": true, "error": true,
	"info": true, "started": true, "complete": true, "keepalive": true,
}

// parseExecNDJSON accepts the body only if every non-empty line is an event
// of a known type and at least one carries output or an exit code, so a
// command that prints JSON isn't mistaken for framing.
func parseExecNDJSON(body []byte) (ExecOutput, bool) {
	out := ExecOutput{ExitCode: ExitUnknown, Framing: FramingNDJSON}
	var stdout, stderr bytes.Buffer
	meaningful := false
	lines := 0
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		lines++
		var ev execEvent
		if err := json.Unmarshal(line, &ev); err != nil || !execEventTypes[ev.Type] {
			return ExecOutput{}, false
		}
		switch ev.Type {
		case "stdout":
			stdout.Write(eventData(ev.Data))
			meaningful = true
		case "stderr":
			stderr.Write(eventData(ev.Data))
			meaningful = true
		case "exit":
			switch {
			case ev.ExitCode != nil:
				out.ExitCode = *ev.ExitCode
			case ev.Code != nil:
				out.ExitCode = *ev.Code
			}
			meaningful = true
		case "error":
			out.Error = firstNonEmpty(ev.Error, ev.Message, string(eventData(ev.Data)))
			meaningful = true
		}
	}
	if lines == 0 || !meaningful {
		return ExecOutput{}, false
	}
	out.Stdout, out.Stderr = stdout.Bytes(), stderr.Bytes()
	return out, true
}

// eventData reads a data field that may be a JSON string or raw JSON.
func eventData(raw json.RawMessage) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return []byte(s)
	}
	return raw
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
