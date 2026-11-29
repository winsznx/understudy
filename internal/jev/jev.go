// Package jev asks TypeSafe's Jev model what condition a Sprite is in (PRD
// 17.3). It only classifies; the code rules and vetoes in internal/decide
// decide what to do with the answer.
package jev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// DefaultModel asks for the newest Jev; the response names the exact
// version, which the decision record keeps.
const DefaultModel = "jev-latest"

// Timeout is the decide step's limit. Past it the deterministic rule decides.
const Timeout = 5 * time.Second

// ModelsPath is the model list path forwarded by the TypeSafe connector.
// It is unverified (V-11).
const ModelsPath = "/v1/models"

// Conditions Jev chooses between.
const (
	Frozen          = "frozen"
	Busy            = "busy"
	Asleep          = "asleep"
	PlatformTrouble = "platform_trouble"
)

// Question and criteria, verbatim from PRD 17.3.
const (
	Instructions     = "What is the condition of this Fly.io Sprite right now?"
	CriteriaFrozen   = "The Sprite reports running but has stopped answering: heartbeats stopped or disk writes stopped completing, and exec probes through the API failed or timed out."
	CriteriaBusy     = "The Sprite is slow because of heavy CPU, memory or disk work, but at least some heartbeats, writes or exec probes still complete."
	CriteriaAsleep   = "The Sprite paused or stopped normally; the API reports warm or cold and nothing failed."
	CriteriaPlatform = "The Sprites API or network is failing for several Sprites at once, not just this one."
)

// Client calls Jev through the TypeSafe connector.
type Client struct {
	gw *gateway.Client
	// Model is sent as "model"; DefaultModel if empty.
	Model string
}

// New returns a client using DefaultModel.
func New(gw *gateway.Client) *Client {
	return &Client{gw: gw, Model: DefaultModel}
}

// criteria is a struct so the body keeps the PRD's order.
type criteria struct {
	Frozen          string `json:"frozen"`
	Busy            string `json:"busy"`
	Asleep          string `json:"asleep"`
	PlatformTrouble string `json:"platform_trouble"`
}

type question struct {
	Type         string   `json:"type"`
	Instructions string   `json:"instructions"`
	Criteria     criteria `json:"criteria"`
}

type request struct {
	Model     string `json:"model"`
	State     string `json:"state"`
	Questions struct {
		Condition question `json:"condition"`
	} `json:"questions"`
}

// RequestBody returns the exact JSON body for a classification of state.
func RequestBody(model, state string) ([]byte, error) {
	if model == "" {
		model = DefaultModel
	}
	r := request{Model: model, State: state}
	r.Questions.Condition = question{
		Type:         "choice",
		Instructions: Instructions,
		Criteria: criteria{
			Frozen:          CriteriaFrozen,
			Busy:            CriteriaBusy,
			Asleep:          CriteriaAsleep,
			PlatformTrouble: CriteriaPlatform,
		},
	}
	return json.Marshal(r)
}

// Answer is Jev's classification.
type Answer struct {
	Choice        string
	Probabilities map[string]float64
	// Confidence is the numeric confidence. If Jev sends a non-numeric
	// label instead, it is kept in ConfidenceLabel and Confidence is 0.
	Confidence      float64
	ConfidenceLabel string
	// Model is the exact version that answered, e.g. "jev-1.13.0".
	Model   string
	Latency time.Duration
	Raw     []byte
}

// P returns the probability for a condition, 0 if absent.
func (a *Answer) P(condition string) float64 {
	return a.Probabilities[condition]
}

type response struct {
	Model   string `json:"model"`
	Answers struct {
		Condition struct {
			Choice        string             `json:"choice"`
			Probabilities map[string]float64 `json:"probabilities"`
			Confidence    json.RawMessage    `json:"confidence"`
		} `json:"condition"`
	} `json:"answers"`
}

// Classify sends one evaluation. It never retries: a second try can't
// finish inside the 5 s budget, and the deterministic rule takes over on
// any error.
func (c *Client) Classify(ctx context.Context, state string) (*Answer, error) {
	body, err := RequestBody(c.Model, state)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := c.gw.Do(ctx, gateway.RoleTypeSafe, gateway.Request{
		Method:   http.MethodPost,
		Path:     "/v1/systemone",
		Header:   http.Header{"Content-Type": {"application/json"}},
		Body:     body,
		Timeout:  Timeout,
		Attempts: 1,
	})
	latency := time.Since(start)
	if err != nil {
		return nil, err
	}
	a, err := ParseAnswer(resp.Body)
	if err != nil {
		return nil, err
	}
	a.Latency = latency
	return a, nil
}

// ParseAnswer reads a /v1/systemone response.
func ParseAnswer(body []byte) (*Answer, error) {
	var r response
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, &ResponseError{Body: string(body), Reason: err.Error()}
	}
	cond := r.Answers.Condition
	switch cond.Choice {
	case Frozen, Busy, Asleep, PlatformTrouble:
	default:
		return nil, &ResponseError{Body: string(body), Reason: fmt.Sprintf("choice %q isn't one of the four conditions", cond.Choice)}
	}
	a := &Answer{
		Choice:        cond.Choice,
		Probabilities: cond.Probabilities,
		Model:         r.Model,
		Raw:           body,
	}
	if a.Probabilities == nil {
		a.Probabilities = map[string]float64{}
	}
	if err := readConfidence(cond.Confidence, a); err != nil {
		return nil, &ResponseError{Body: string(body), Reason: err.Error()}
	}
	return a, nil
}

func readConfidence(raw json.RawMessage, a *Answer) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		a.Confidence = f
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("confidence %s is neither a number nor a string", raw)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		a.Confidence = f
		return nil
	}
	a.ConfidenceLabel = s
	return nil
}

// ResponseError means Jev answered 2xx with a body Understudy can't use.
type ResponseError struct {
	Body   string
	Reason string
}

func (e *ResponseError) Error() string {
	body := e.Body
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("jev: unusable answer (%s): %s", e.Reason, body)
}

// Models lists model names for the Setup test call. The list's shape is
// undocumented here, so it accepts {"data":[{"id"}]}, {"models":[…]} or a
// bare array of strings or objects.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	resp, err := c.gw.Do(ctx, gateway.RoleTypeSafe, gateway.Request{Path: ModelsPath, Timeout: Timeout, Attempts: 1})
	if err != nil {
		return nil, err
	}
	names, err := parseModels(resp.Body)
	if err != nil {
		return nil, &ResponseError{Body: string(resp.Body), Reason: err.Error()}
	}
	return names, nil
}

func parseModels(body []byte) ([]string, error) {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, err
	}
	if m, ok := root.(map[string]any); ok {
		for _, k := range []string{"data", "models", "items"} {
			if list, ok := m[k].([]any); ok {
				root = list
				break
			}
		}
	}
	list, ok := root.([]any)
	if !ok {
		return nil, errors.New("no model list in response")
	}
	var out []string
	for _, item := range list {
		switch v := item.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			for _, k := range []string{"id", "name", "model"} {
				if s, ok := v[k].(string); ok && s != "" {
					out = append(out, s)
					break
				}
			}
		}
	}
	return out, nil
}

// Summary renders the board's line, e.g.
// "Jev: frozen 93% · busy 6% · asleep 0% · platform 1%".
func (a *Answer) Summary() string {
	parts := make([]string, 0, 4)
	for _, k := range []struct{ key, label string }{
		{Frozen, "frozen"}, {Busy, "busy"}, {Asleep, "asleep"}, {PlatformTrouble, "platform"},
	} {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", k.label, a.P(k.key)*100))
	}
	return "Jev: " + strings.Join(parts, " · ")
}
