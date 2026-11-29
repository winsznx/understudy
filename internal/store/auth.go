package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Lifetimes from F1 AC2 and AC3.
const (
	LoginTokenTTL = 10 * time.Minute
	SessionTTL    = 12 * time.Hour
)

// IssueLoginToken creates a single-use sign-in token valid for
// LoginTokenTTL. Only its SHA-256 is stored, so a leaked database or backup
// can't sign anyone in.
func (s *Store) IssueLoginToken(ctx context.Context) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO login_token (hash, expires_at) VALUES (?, ?)`,
		hashToken(token), formatTime(s.now().Add(LoginTokenTTL)))
	if err != nil {
		return "", fmt.Errorf("issue login token: %w", err)
	}
	return token, nil
}

// ConsumeLoginToken spends a sign-in token. The conditional UPDATE makes
// spending atomic: of two concurrent uses, exactly one succeeds. Failure is
// ErrTokenInvalid, ErrTokenUsed or ErrTokenExpired.
func (s *Store) ConsumeLoginToken(ctx context.Context, token string) error {
	hash := hashToken(token)
	now := formatTime(s.now())
	res, err := s.db.ExecContext(ctx, `UPDATE login_token SET used_at = ? WHERE hash = ? AND used_at IS NULL AND expires_at > ?`,
		now, hash, now)
	if err != nil {
		return err
	}
	n, err := rowsAffected(res)
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	var used sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT used_at FROM login_token WHERE hash = ?`, hash).Scan(&used)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrTokenInvalid
	case err != nil:
		return err
	case used.Valid:
		return ErrTokenUsed
	}
	return ErrTokenExpired
}

// PruneLoginTokens deletes expired tokens.
func (s *Store) PruneLoginTokens(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM login_token WHERE expires_at <= ?`, formatTime(s.now()))
	if err != nil {
		return 0, err
	}
	return rowsAffected(res)
}

// WebSession is a signed-in browser. Token is the cookie value and is only
// known at creation; the database holds its hash.
type WebSession struct {
	Token     string
	CSRF      string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// CreateWebSession starts a session with a fresh cookie token and CSRF
// token, expiring after SessionTTL of inactivity.
func (s *Store) CreateWebSession(ctx context.Context) (WebSession, error) {
	token, err := randomToken()
	if err != nil {
		return WebSession{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return WebSession{}, err
	}
	now := s.now().UTC()
	ws := WebSession{Token: token, CSRF: csrf, ExpiresAt: now.Add(SessionTTL), CreatedAt: now}
	_, err = s.db.ExecContext(ctx, `INSERT INTO web_session (hash, csrf, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		hashToken(token), csrf, formatTime(ws.ExpiresAt), formatTime(now))
	if err != nil {
		return WebSession{}, fmt.Errorf("create session: %w", err)
	}
	return ws, nil
}

// TouchWebSession validates a session cookie and slides its expiry to
// SessionTTL from now (F1 AC3). It returns the session with its CSRF token,
// or ErrSessionInvalid or ErrSessionExpired.
func (s *Store) TouchWebSession(ctx context.Context, token string) (WebSession, error) {
	hash := hashToken(token)
	now := s.now().UTC()
	ws := WebSession{Token: token, ExpiresAt: now.Add(SessionTTL)}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var expires, created string
		err := tx.QueryRowContext(ctx, `SELECT csrf, expires_at, created_at FROM web_session WHERE hash = ?`, hash).
			Scan(&ws.CSRF, &expires, &created)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionInvalid
		}
		if err != nil {
			return err
		}
		exp, err := parseTime(expires)
		if err != nil {
			return err
		}
		if !now.Before(exp) {
			return ErrSessionExpired
		}
		if ws.CreatedAt, err = parseTime(created); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE web_session SET expires_at = ? WHERE hash = ?`, formatTime(ws.ExpiresAt), hash)
		return err
	})
	if err != nil {
		return WebSession{}, err
	}
	return ws, nil
}

// DeleteWebSession signs a browser out. Deleting an unknown session is not
// an error, so signing out twice is harmless.
func (s *Store) DeleteWebSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM web_session WHERE hash = ?`, hashToken(token))
	return err
}

// PruneWebSessions deletes expired sessions.
func (s *Store) PruneWebSessions(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM web_session WHERE expires_at <= ?`, formatTime(s.now()))
	if err != nil {
		return 0, err
	}
	return rowsAffected(res)
}
