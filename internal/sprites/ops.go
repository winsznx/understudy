package sprites

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// MaxWriteFile is the API's body limit for fs/write; larger bodies get 413.
const MaxWriteFile = 16 << 20

// WriteResult is WriteResponse.
type WriteResult struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mode string `json:"mode"`
}

// WriteFile writes data to an absolute or /-relative path, creating parent
// directories.
func (c *Client) WriteFile(ctx context.Context, name, path string, data []byte, mode fs.FileMode) (*WriteResult, error) {
	if len(data) > MaxWriteFile {
		return nil, fmt.Errorf("writing %s on %s: %d bytes is over the API's 16 MiB file limit; split the file or copy it with exec", path, name, len(data))
	}
	q := url.Values{
		"path":       {path},
		"workingDir": {"/"},
		"mode":       {fmt.Sprintf("%04o", mode.Perm())},
		"mkdir":      {"true"},
	}
	resp, err := c.gw.Do(ctx, role, gateway.Request{
		Method: http.MethodPut,
		Path:   spritePath(name) + "/fs/write",
		Query:  q,
		Header: http.Header{"Content-Type": {"application/octet-stream"}},
		Body:   data,
	})
	if err != nil {
		return nil, err
	}
	var w WriteResult
	if err := json.Unmarshal(resp.Body, &w); err != nil {
		return nil, decodeErr(http.MethodPut, spritePath(name)+"/fs/write", resp.Body, err)
	}
	return &w, nil
}

// ReadFile returns a file's raw bytes.
func (c *Client) ReadFile(ctx context.Context, name, path string) ([]byte, error) {
	resp, err := c.gw.Do(ctx, role, gateway.Request{
		Path:  spritePath(name) + "/fs/read",
		Query: url.Values{"path": {path}, "workingDir": {"/"}},
	})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ServiceState is a service's runtime state.
type ServiceState struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	PID       int    `json:"pid,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Service is ServiceResponse. OpenAPI lists no env field (V-25), so Env is
// filled only if the API returns it anyway.
type Service struct {
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Needs    []string          `json:"needs"`
	Dir      string            `json:"dir,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	HTTPPort *int              `json:"http_port"`
	State    *ServiceState     `json:"state"`
}

// ServiceRequest is the body of PUT /services/{name}. Cmd, Args and Needs
// are required by the API, so nil slices are sent as [].
type ServiceRequest struct {
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Needs    []string          `json:"needs"`
	Dir      string            `json:"dir,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	HTTPPort *int              `json:"http_port,omitempty"`
}

// ListServices returns every service on a Sprite.
func (c *Client) ListServices(ctx context.Context, name string) ([]Service, error) {
	var out []Service
	if err := c.getJSON(ctx, gateway.Request{Path: spritePath(name) + "/services"}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetService returns one service.
func (c *Client) GetService(ctx context.Context, name, svc string) (*Service, error) {
	var out Service
	if err := c.getJSON(ctx, gateway.Request{Path: servicePath(name, svc)}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutService creates or replaces a service. PUT is idempotent, so the
// gateway's retries are safe here.
func (c *Client) PutService(ctx context.Context, name, svc string, req ServiceRequest) (*Service, error) {
	if req.Cmd == "" {
		return nil, fmt.Errorf("service %s: cmd is required", svc)
	}
	if req.Args == nil {
		req.Args = []string{}
	}
	if req.Needs == nil {
		req.Needs = []string{}
	}
	resp, err := c.sendJSON(ctx, http.MethodPut, servicePath(name, svc), req, 0)
	if err != nil {
		return nil, err
	}
	var out Service
	if jerr := json.Unmarshal(resp.Body, &out); jerr == nil {
		return &out, nil
	}
	// The PUT takes a log-monitoring duration like start does, so it may
	// answer with the same NDJSON log stream instead of a ServiceResponse.
	if _, serr := parseServiceEvents(resp.Body); serr != nil {
		return nil, serr
	}
	return &Service{Name: svc, Cmd: req.Cmd, Args: req.Args, Needs: req.Needs, Dir: req.Dir, HTTPPort: req.HTTPPort}, nil
}

// ServiceEvent is one line of a service log stream.
type ServiceEvent struct {
	Type      string            `json:"type"`
	Data      string            `json:"data,omitempty"`
	ExitCode  *int              `json:"exit_code,omitempty"`
	Timestamp int64             `json:"timestamp,omitempty"`
	LogFiles  map[string]string `json:"log_files,omitempty"`
}

// StreamError is an "error" event in an NDJSON stream from the API.
type StreamError struct {
	Op      string
	Message string
	Code    string
}

func (e *StreamError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Op, e.Message, e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Op, e.Message)
}

// RestartService restarts a service and returns its log events.
func (c *Client) RestartService(ctx context.Context, name, svc string) ([]ServiceEvent, error) {
	return c.serviceAction(ctx, name, svc, "restart")
}

// StartService starts a service and returns its log events.
func (c *Client) StartService(ctx context.Context, name, svc string) ([]ServiceEvent, error) {
	return c.serviceAction(ctx, name, svc, "start")
}

// StopService stops a service and returns its log events.
func (c *Client) StopService(ctx context.Context, name, svc string) ([]ServiceEvent, error) {
	return c.serviceAction(ctx, name, svc, "stop")
}

func (c *Client) serviceAction(ctx context.Context, name, svc, action string) ([]ServiceEvent, error) {
	resp, err := c.gw.Do(ctx, role, gateway.Request{Method: http.MethodPost, Path: servicePath(name, svc) + "/" + action})
	if err != nil {
		return nil, err
	}
	evs, err := parseServiceEvents(resp.Body)
	if err != nil {
		var se *StreamError
		if errors.As(err, &se) {
			se.Op = fmt.Sprintf("%s %s on %s", action, svc, name)
		}
		return evs, err
	}
	return evs, nil
}

func parseServiceEvents(body []byte) ([]ServiceEvent, error) {
	var out []ServiceEvent
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev ServiceEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return out, &DecodeError{Method: http.MethodPost, Path: "services", Body: string(body), Err: err}
		}
		out = append(out, ev)
		if ev.Type == "error" {
			return out, &StreamError{Op: "service", Message: ev.Data}
		}
	}
	return out, nil
}

func servicePath(name, svc string) string {
	return spritePath(name) + "/services/" + url.PathEscape(svc)
}

// Checkpoint is CheckpointInfo.
type Checkpoint struct {
	ID         string    `json:"id"`
	CreateTime time.Time `json:"create_time"`
	Comment    string    `json:"comment,omitempty"`
	Health     string    `json:"health,omitempty"`
	SourceID   string    `json:"source_id,omitempty"`
}

// ListCheckpoints returns a Sprite's checkpoints.
func (c *Client) ListCheckpoints(ctx context.Context, name string) ([]Checkpoint, error) {
	return c.listCheckpoints(ctx, name, 0, 0)
}

func (c *Client) listCheckpoints(ctx context.Context, name string, timeout time.Duration, attempts int) ([]Checkpoint, error) {
	var out []Checkpoint
	if err := c.getJSON(ctx, gateway.Request{Path: spritePath(name) + "/checkpoints", Timeout: timeout, Attempts: attempts}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CheckpointTimeout bounds checkpoint creation, which streams progress
// until the copy-on-write snapshot is taken.
const CheckpointTimeout = 3 * time.Minute

type streamEvent struct {
	Type  string `json:"type"`
	Data  string `json:"data"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// CheckpointResult is a finished checkpoint.
type CheckpointResult struct {
	// Complete is the complete event's data, e.g.
	// "Checkpoint v3 created successfully".
	Complete string
	// Info holds every info event's data, in order.
	Info []string
}

// CreateCheckpoint takes a checkpoint and reads the NDJSON stream to its
// complete event. It is never retried: a frozen Sprite may take the
// snapshot and then fail to answer, and a second one isn't wanted.
func (c *Client) CreateCheckpoint(ctx context.Context, name, comment string) (*CheckpointResult, error) {
	body, err := json.Marshal(map[string]string{"comment": comment})
	if err != nil {
		return nil, err
	}
	resp, err := c.gw.Do(ctx, role, gateway.Request{
		Method:   http.MethodPost,
		Path:     spritePath(name) + "/checkpoint",
		Header:   http.Header{"Content-Type": {"application/json"}},
		Body:     body,
		Timeout:  CheckpointTimeout,
		Attempts: 1,
		Stream:   true,
	})
	if err != nil {
		return nil, err
	}
	defer resp.Raw.Body.Close()
	return readCheckpointStream(resp.Raw.Body, name)
}

func readCheckpointStream(r io.Reader, name string) (*CheckpointResult, error) {
	op := "checkpoint " + name
	res := &CheckpointResult{}
	var transcript strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if transcript.Len() < 4096 {
			transcript.Write(line)
			transcript.WriteByte('\n')
		}
		var ev streamEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, &DecodeError{Method: http.MethodPost, Path: op, Body: transcript.String(), Err: err}
		}
		switch ev.Type {
		case "info":
			res.Info = append(res.Info, ev.Data)
		case "error":
			return nil, &StreamError{Op: op, Message: ev.Error, Code: ev.Code}
		case "complete":
			res.Complete = ev.Data
			return res, nil
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: stream broke before complete: %w", op, err)
	}
	return nil, fmt.Errorf("%s: stream ended without a complete event: %s", op, strings.TrimSpace(transcript.String()))
}

// NetworkRule is one network policy rule.
type NetworkRule struct {
	Action  string `json:"action,omitempty"`
	Domain  string `json:"domain,omitempty"`
	Include string `json:"include,omitempty"`
}

// NetworkPolicy is NetworkPolicyRequest.
type NetworkPolicy struct {
	Rules []NetworkRule `json:"rules"`
}

// GetNetworkPolicy reads a Sprite's outbound network policy.
func (c *Client) GetNetworkPolicy(ctx context.Context, name string) (*NetworkPolicy, error) {
	var p NetworkPolicy
	if err := c.getJSON(ctx, gateway.Request{Path: spritePath(name) + "/policy/network"}, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// SetNetworkPolicy replaces a Sprite's outbound network policy.
func (c *Client) SetNetworkPolicy(ctx context.Context, name string, p NetworkPolicy) error {
	if p.Rules == nil {
		p.Rules = []NetworkRule{}
	}
	_, err := c.sendJSON(ctx, http.MethodPost, spritePath(name)+"/policy/network", p, 0)
	return err
}

// MemoryPolicy is ResourcesPolicyMemory.
type MemoryPolicy struct {
	LimitMB   int   `json:"limit_mb"`
	Autoscale *bool `json:"autoscale,omitempty"`
}

// ResourcesPolicy is ResourcesPolicyDoc.
type ResourcesPolicy struct {
	Memory *MemoryPolicy `json:"memory,omitempty"`
}

// GetResourcesPolicy reads a Sprite's resource policy.
func (c *Client) GetResourcesPolicy(ctx context.Context, name string) (*ResourcesPolicy, error) {
	var p ResourcesPolicy
	if err := c.getJSON(ctx, gateway.Request{Path: spritePath(name) + "/policy/resources"}, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// SetResourcesPolicy sets a Sprite's resource policy. Trial T3 uses it to
// cap memory on a demo Sprite and induce the freeze.
func (c *Client) SetResourcesPolicy(ctx context.Context, name string, p ResourcesPolicy) error {
	_, err := c.sendJSON(ctx, http.MethodPost, spritePath(name)+"/policy/resources", p, 0)
	return err
}

// UsageQuery selects GET /v1/usage.
type UsageQuery struct {
	Start time.Time
	// End defaults to now on the server.
	End time.Time
	// Interval such as "1h" or "auto"; empty for a single total.
	Interval string
	// GroupBy "sprite" breaks totals down per Sprite.
	GroupBy string
}

// UsageBucket is one time bucket of usage.
type UsageBucket struct {
	Start                 time.Time  `json:"start"`
	End                   time.Time  `json:"end"`
	LastRecordedAt        *time.Time `json:"last_recorded_at"`
	CPUTimeSec            float64    `json:"cpu_time_sec"`
	ReservedMemoryByteSec float64    `json:"reserved_memory_byte_sec"`
	SpriteRef             string     `json:"sprite_ref,omitempty"`
}

// Usage is UsageResponse.
type Usage struct {
	Start    time.Time     `json:"start"`
	End      time.Time     `json:"end"`
	Interval *string       `json:"interval"`
	Partial  bool          `json:"partial"`
	Buckets  []UsageBucket `json:"usage"`
}

// Usage reads recorded org usage.
func (c *Client) Usage(ctx context.Context, q UsageQuery) (*Usage, error) {
	if q.Start.IsZero() {
		return nil, errors.New("usage: start is required")
	}
	v := url.Values{"start": {q.Start.UTC().Format(time.RFC3339)}}
	if !q.End.IsZero() {
		v.Set("end", q.End.UTC().Format(time.RFC3339))
	}
	if q.Interval != "" {
		v.Set("interval", q.Interval)
	}
	if q.GroupBy != "" {
		v.Set("group_by", q.GroupBy)
	}
	var u Usage
	if err := c.getJSON(ctx, gateway.Request{Path: "/v1/usage", Query: v}, &u); err != nil {
		return nil, err
	}
	return &u, nil
}
