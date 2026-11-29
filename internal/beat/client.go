package beat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// Keeper routes the helper calls (PRD 16.1).
const (
	HeartbeatPath = "/api/v1/heartbeat"
	SavesPath     = "/api/v1/saves"
	EnvPath       = "/api/v1/env"
)

// RequestTimeout bounds every call to the keeper, so a frozen keeper costs
// one heartbeat slot rather than piling up connections.
const RequestTimeout = 10 * time.Second

// ErrRateLimited is matched by a StatusError for a 429. The keeper allows
// one heartbeat per 2 s per Sprite.
var ErrRateLimited = errors.New("keeper rate limit")

// StatusError is a non-2xx answer from the keeper.
type StatusError struct {
	Path string
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("keeper %s: %d %s", e.Path, e.Code, strings.TrimSpace(e.Body))
}

// Is lets errors.Is(err, ErrRateLimited) match a 429.
func (e *StatusError) Is(target error) bool {
	return target == ErrRateLimited && e.Code == http.StatusTooManyRequests
}

// Client makes HMAC-signed POSTs to the keeper (PRD 16.2).
type Client struct {
	// KeeperURL is the keeper's base URL, for example https://keeper.sprites.app.
	KeeperURL string
	Sprite    string
	Key       []byte
	// HTTP defaults to a client with RequestTimeout. A supplied client still
	// gets RequestTimeout per request.
	HTTP *http.Client
	// Now is the signing clock; nil means time.Now.
	Now func() time.Time
}

// Post marshals v, signs the exact bytes sent and POSTs them to path.
func (c *Client) Post(ctx context.Context, path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.KeeperURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(proto.HeaderSignature, proto.Sign(c.Key, body, now()))
	req.Header.Set(proto.HeaderSprite, c.Sprite)

	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// Reading a bounded amount and draining lets the connection be reused
	// without trusting the keeper to send a small body.
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return &StatusError{Path: path, Code: resp.StatusCode, Body: string(msg)}
	}
	return nil
}

// PostHeartbeat sends one heartbeat.
func (c *Client) PostHeartbeat(ctx context.Context, hb proto.Heartbeat) error {
	return c.Post(ctx, HeartbeatPath, hb)
}

// PostSave reports a finished save.
func (c *Client) PostSave(ctx context.Context, rec proto.SaveRecord) error {
	return c.Post(ctx, SavesPath, rec)
}

// PostEnv sends the environment manifest.
func (c *Client) PostEnv(ctx context.Context, m proto.EnvManifest) error {
	return c.Post(ctx, EnvPath, m)
}

var defaultHTTP = &http.Client{Timeout: RequestTimeout}
