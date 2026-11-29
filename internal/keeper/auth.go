package keeper

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

// LoginURL issues a one-time sign-in link (`understudy login`).
func (k *Keeper) LoginURL(ctx context.Context) (string, error) {
	token, err := k.Store.IssueLoginToken(ctx)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(k.PublicURL(ctx), "/")
	if base == "" {
		base = "https://" + k.cfg.KeeperName + ".sprites.app"
	}
	return base + "/auth/login?t=" + url.QueryEscape(token), nil
}

// RedeemLogin implements view.Auth.
func (k *Keeper) RedeemLogin(ctx context.Context, token string) (string, string, error) {
	if err := k.Store.ConsumeLoginToken(ctx, token); err != nil {
		switch {
		case errors.Is(err, store.ErrTokenUsed):
			return "", "", view.ErrLinkUsed
		case errors.Is(err, store.ErrTokenExpired), errors.Is(err, store.ErrTokenInvalid):
			return "", "", view.ErrLinkExpired
		}
		return "", "", err
	}
	sess, err := k.Store.CreateWebSession(ctx)
	if err != nil {
		return "", "", err
	}
	return sess.Token, sess.CSRF, nil
}

// Session implements view.Auth, sliding the session's expiry.
func (k *Keeper) Session(ctx context.Context, session string) (string, bool) {
	sess, err := k.Store.TouchWebSession(ctx, session)
	if err != nil {
		return "", false
	}
	return sess.CSRF, true
}

// Logout implements view.Auth.
func (k *Keeper) Logout(ctx context.Context, session string) error {
	return k.Store.DeleteWebSession(ctx, session)
}
