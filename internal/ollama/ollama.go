// Package ollama drafts support reports with Ollama Cloud (PRD 17.4). It
// only writes text; internal/report validates the draft and falls back to
// the template.
package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// DefaultModel is the name used in Ollama's own docs example; the real
// choice is made from Tags at build time (V-12).
const DefaultModel = "gpt-oss:120b"

// Timeout is the report step's limit (F12 AC3).
const Timeout = 30 * time.Second

// SystemPrompt is verbatim from PRD 17.4.
const SystemPrompt = `You write bug reports for the Fly.io community forum's Questions / Help category. Use plain, factual sentences. Use only facts from the incident record. Copy every error message exactly, in code formatting. Give times in UTC. Do not guess causes. Do not apologise or speculate. Structure: a title line; "What happened" (timeline); "What I checked" (each probe, result, error); "Current state" (the Sprite has been left untouched for inspection; give its name, org, Sprite ID, version and storage driver); "Last good copy" (UTC time and save number); "What I'd like" (please inspect the Sprite; if useful, the UTC time of the last good save for a storage fork).`

// Client calls Ollama Cloud through its connector.
type Client struct {
	gw *gateway.Client
	// Model is the chat model; DefaultModel if empty.
	Model string
}

// New returns a client using DefaultModel.
func New(gw *gateway.Client) *Client {
	return &Client{gw: gw, Model: DefaultModel}
}

// Tags returns the names of the models the connector can use.
func (c *Client) Tags(ctx context.Context) ([]string, error) {
	resp, err := c.gw.Do(ctx, gateway.RoleOllama, gateway.Request{Path: "/api/tags"})
	if err != nil {
		return nil, err
	}
	var out struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, &ResponseError{Body: string(resp.Body), Reason: err.Error()}
	}
	names := make([]string, 0, len(out.Models))
	for _, m := range out.Models {
		if m.Name != "" {
			names = append(names, m.Name)
		} else if m.Model != "" {
			names = append(names, m.Model)
		}
	}
	return names, nil
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
	Stream   bool      `json:"stream"`
}

// Draft is the model's report text.
type Draft struct {
	Content string
	Model   string
	Latency time.Duration
}

// DraftReport sends the incident record as the user message. incident may
// be raw JSON ([]byte or json.RawMessage) or a value to marshal. It is
// never retried: one try already uses the whole 30 s budget, and the
// template report is the fallback.
func (c *Client) DraftReport(ctx context.Context, incident any) (*Draft, error) {
	record, err := incidentJSON(incident)
	if err != nil {
		return nil, err
	}
	model := c.Model
	if model == "" {
		model = DefaultModel
	}
	body, err := json.Marshal(chatRequest{
		Model: model,
		Messages: []message{
			{Role: "system", Content: SystemPrompt},
			{Role: "user", Content: record},
		},
		Stream: false,
	})
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := c.gw.Do(ctx, gateway.RoleOllama, gateway.Request{
		Method:   http.MethodPost,
		Path:     "/api/chat",
		Header:   http.Header{"Content-Type": {"application/json"}},
		Body:     body,
		Timeout:  Timeout,
		Attempts: 1,
	})
	latency := time.Since(start)
	if err != nil {
		return nil, err
	}
	var out struct {
		Model   string `json:"model"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, &ResponseError{Body: string(resp.Body), Reason: err.Error()}
	}
	if out.Error != "" {
		return nil, &ResponseError{Body: string(resp.Body), Reason: out.Error}
	}
	if strings.TrimSpace(out.Message.Content) == "" {
		return nil, &ResponseError{Body: string(resp.Body), Reason: "empty message.content"}
	}
	if out.Model == "" {
		out.Model = model
	}
	return &Draft{Content: out.Message.Content, Model: out.Model, Latency: latency}, nil
}

func incidentJSON(incident any) (string, error) {
	var raw []byte
	switch v := incident.(type) {
	case nil:
		return "", errors.New("ollama: no incident record")
	case json.RawMessage:
		raw = v
	case []byte:
		raw = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("ollama: encoding incident record: %w", err)
		}
		return string(b), nil
	}
	if !json.Valid(raw) {
		return "", errors.New("ollama: incident record isn't valid JSON")
	}
	return string(raw), nil
}

// ResponseError means Ollama answered 2xx with a body that has no usable
// draft.
type ResponseError struct {
	Body   string
	Reason string
}

func (e *ResponseError) Error() string {
	body := e.Body
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("ollama: unusable answer (%s): %s", e.Reason, body)
}
