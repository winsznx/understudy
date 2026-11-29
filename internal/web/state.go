package web

import (
	"crypto/rand"
	"sync"
	"time"
)

// confirmTTL is how long a forum-post confirmation stays valid (PRD 18.1).
const confirmTTL = 5 * time.Minute

// confirmStore holds the one-time tokens the post dialog is issued, each
// bound to one report and one session, so a token can't post a different
// report or be replayed from another browser.
type confirmStore struct {
	now    func() time.Time
	mu     sync.Mutex
	tokens map[string]confirmation
}

type confirmation struct {
	report  int64
	session string
	expires time.Time
}

func newConfirmStore(now func() time.Time) *confirmStore {
	return &confirmStore{now: now, tokens: make(map[string]confirmation)}
}

func (c *confirmStore) issue(report int64, sessionKey string) string {
	token := rand.Text()
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for t, v := range c.tokens {
		if now.After(v.expires) {
			delete(c.tokens, t)
		}
	}
	c.tokens[token] = confirmation{report: report, session: sessionKey, expires: now.Add(confirmTTL)}
	return token
}

// redeem consumes token, whether or not it matches, so a guessed or stale
// token can't be retried.
func (c *confirmStore) redeem(token string, report int64, sessionKey string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.tokens[token]
	if !ok {
		return false
	}
	delete(c.tokens, token)
	return v.report == report && v.session == sessionKey && !c.now().After(v.expires)
}
