package sprites

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/winsznx/understudy/internal/gateway"
)

func TestParseExecOutput(t *testing.T) {
	cases := []struct {
		name           string
		body           string
		ct             string
		header         map[string]string
		stdout, stderr string
		exit           int
		framing        Framing
	}{
		{
			name:    "binary frames",
			body:    "\x01hello \x02oops\n\x01world\n\x03\x00",
			stdout:  "hello world\n",
			stderr:  "oops\n",
			exit:    0,
			framing: FramingBinary,
		},
		{
			name:    "binary exit code that looks like a frame byte",
			body:    "\x02fail\n\x03\x02",
			stderr:  "fail\n",
			exit:    2,
			framing: FramingBinary,
		},
		{
			name:    "binary without exit",
			body:    "\x01partial",
			stdout:  "partial",
			exit:    ExitUnknown,
			framing: FramingBinary,
		},
		{
			name:    "ndjson",
			body:    "{\"type\":\"stdout\",\"data\":\"hi\\n\"}\n{\"type\":\"stderr\",\"data\":\"warn\\n\"}\n{\"type\":\"exit\",\"exit_code\":3}\n",
			stdout:  "hi\n",
			stderr:  "warn\n",
			exit:    3,
			framing: FramingNDJSON,
		},
		{
			name:    "ndjson by content type",
			ct:      "application/x-ndjson; charset=utf-8",
			body:    "{\"type\":\"exit\",\"exit_code\":0}\n",
			exit:    0,
			framing: FramingNDJSON,
		},
		{
			name:    "json output from the command stays raw",
			body:    "{\"dependencies\":{}}\n",
			stdout:  "{\"dependencies\":{}}\n",
			exit:    ExitUnknown,
			framing: FramingRaw,
		},
		{
			name:    "json lines with an unknown type stay raw",
			body:    "{\"type\":\"module\"}\n",
			stdout:  "{\"type\":\"module\"}\n",
			exit:    ExitUnknown,
			framing: FramingRaw,
		},
		{
			name:    "raw",
			body:    "hi\n",
			stdout:  "hi\n",
			exit:    ExitUnknown,
			framing: FramingRaw,
		},
		{
			name:    "raw with exit header",
			body:    "x86_64\n",
			header:  map[string]string{"X-Exit-Code": "0"},
			stdout:  "x86_64\n",
			exit:    0,
			framing: FramingRaw,
		},
		{
			name:    "empty",
			body:    "",
			exit:    ExitUnknown,
			framing: FramingRaw,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.ct != "" {
				h.Set("Content-Type", tc.ct)
			}
			for k, v := range tc.header {
				h.Set(k, v)
			}
			out := ParseExecOutput([]byte(tc.body), h)
			if string(out.Stdout) != tc.stdout || string(out.Stderr) != tc.stderr || out.ExitCode != tc.exit || out.Framing != tc.framing {
				t.Fatalf("got stdout %q stderr %q exit %d framing %s", out.Stdout, out.Stderr, out.ExitCode, out.Framing)
			}
		})
	}
}

func TestParseExecNDJSONErrorEvent(t *testing.T) {
	out := ParseExecOutput([]byte("{\"type\":\"error\",\"error\":\"command not found\"}\n"), http.Header{})
	if out.Framing != FramingNDJSON || out.Error != "command not found" || out.ExitCode != ExitUnknown {
		t.Fatalf("%+v", out)
	}
}

func TestExecSendsQueryAndStdin(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/sprites/mason/exec" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if strings.Join(q["cmd"], " ") != "sh -c cat > /tmp/x" || q.Get("dir") != "/home/sprite" || strings.Join(q["env"], ",") != "A=1,B=2" || q.Get("stdin") != "true" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != "payload" {
			t.Errorf("stdin %q", b)
		}
		w.Write([]byte("\x01done\n\x03\x00"))
	})
	res, err := c.Exec(context.Background(), "mason", ExecRequest{
		Cmd:   []string{"sh", "-c", "cat > /tmp/x"},
		Dir:   "/home/sprite",
		Env:   []string{"A=1", "B=2"},
		Stdin: []byte("payload"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "done\n" || res.ExitCode != 0 || res.Framing != FramingBinary || string(res.Raw) != "\x01done\n\x03\x00" || calls.Load() != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestExecDefaultsToOneAttempt(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "boom")
	})
	_, err := c.Exec(context.Background(), "mason", ExecRequest{Cmd: []string{"make"}})
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Body != "boom" || calls.Load() != 1 {
		t.Fatalf("err %v, %d calls", err, calls.Load())
	}
}

func TestExecGuards(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	if _, err := c.Exec(context.Background(), "mason", ExecRequest{}); err == nil {
		t.Fatal("empty command accepted")
	}
	if _, err := c.Exec(context.Background(), "mason", ExecRequest{Cmd: []string{"cat"}, Stdin: make([]byte, MaxExecStdin+1)}); err == nil {
		t.Fatal("oversized stdin accepted")
	}
	if calls.Load() != 0 {
		t.Fatalf("%d calls", calls.Load())
	}
}
