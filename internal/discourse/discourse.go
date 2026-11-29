// Package discourse posts the support report to the Fly.io community forum
// through the Discourse connector, which acts with the owner's own account
// (PRD 17.6). Posting happens only after the owner confirms.
package discourse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/winsznx/understudy/internal/gateway"
)

// DefaultForum is the public forum URL topic links are built on.
const DefaultForum = "https://community.fly.io"

// The Questions / Help category. FallbackHelpCategoryID comes from the URL
// https://community.fly.io/c/questions-and-help/11 (V-14).
const (
	HelpCategoryName       = "Questions / Help"
	HelpCategorySlug       = "questions-and-help"
	FallbackHelpCategoryID = 11
)

// Client calls the forum.
type Client struct {
	gw *gateway.Client
	// Forum is the public base URL for topic links.
	Forum string
}

// New returns a client for community.fly.io.
func New(gw *gateway.Client) *Client {
	return &Client{gw: gw, Forum: DefaultForum}
}

// ForumError is a forum failure with its errors array word for word.
type ForumError struct {
	Status int
	Errors []string
	Err    *gateway.Error
}

func (e *ForumError) Error() string {
	if len(e.Errors) == 0 {
		return e.Err.Error()
	}
	return strings.Join(e.Errors, " ")
}

func (e *ForumError) Unwrap() error { return e.Err }

// User is the account the connector posts as.
type User struct {
	ID       int    `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
}

// CurrentUser reads GET /session/current.json, the Setup screen's test call.
func (c *Client) CurrentUser(ctx context.Context) (*User, error) {
	var out struct {
		CurrentUser *User `json:"current_user"`
	}
	if err := c.getJSON(ctx, "/session/current.json", &out); err != nil {
		return nil, err
	}
	if out.CurrentUser == nil {
		return nil, errors.New("discourse: the connector isn't signed in as a forum user")
	}
	return out.CurrentUser, nil
}

// Category is a forum category.
type Category struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
	// Fallback is true when the category list didn't include Questions /
	// Help and FallbackHelpCategoryID is used instead.
	Fallback bool `json:"-"`
}

// Categories lists the forum's top-level categories.
func (c *Client) Categories(ctx context.Context) ([]Category, error) {
	var out struct {
		CategoryList struct {
			Categories []Category `json:"categories"`
		} `json:"category_list"`
	}
	if err := c.getJSON(ctx, "/categories.json", &out); err != nil {
		return nil, err
	}
	return out.CategoryList.Categories, nil
}

// HelpCategory finds Questions / Help by name or slug, falling back to ID
// 11 when the list answers but doesn't include it.
func (c *Client) HelpCategory(ctx context.Context) (Category, error) {
	cats, err := c.Categories(ctx)
	if err != nil {
		return Category{}, err
	}
	for _, cat := range cats {
		if cat.Slug == HelpCategorySlug || strings.EqualFold(strings.TrimSpace(cat.Name), HelpCategoryName) {
			return cat, nil
		}
	}
	return Category{ID: FallbackHelpCategoryID, Name: HelpCategoryName, Slug: HelpCategorySlug, Fallback: true}, nil
}

// Topic is a created topic.
type Topic struct {
	PostID  int
	TopicID int
	Slug    string
	URL     string
}

// CreateTopic posts a new topic with POST /posts.json. It is never retried:
// a retry after a lost response would post the report twice.
func (c *Client) CreateTopic(ctx context.Context, title, raw string, categoryID int) (*Topic, error) {
	body, err := json.Marshal(map[string]any{"title": title, "raw": raw, "category": categoryID})
	if err != nil {
		return nil, err
	}
	resp, err := c.gw.Do(ctx, gateway.RoleDiscourse, gateway.Request{
		Method:   http.MethodPost,
		Path:     "/posts.json",
		Header:   http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}},
		Body:     body,
		Attempts: 1,
	})
	if err != nil {
		return nil, wrap(err)
	}
	var out struct {
		ID        int      `json:"id"`
		TopicID   int      `json:"topic_id"`
		TopicSlug string   `json:"topic_slug"`
		Errors    []string `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("discourse: unexpected response (%v): %s", err, resp.Body)
	}
	if len(out.Errors) > 0 {
		return nil, &ForumError{Status: resp.Status, Errors: out.Errors, Err: &gateway.Error{Role: gateway.RoleDiscourse, Method: http.MethodPost, Path: "/posts.json", Status: resp.Status, Body: string(resp.Body)}}
	}
	if out.TopicID == 0 {
		return nil, fmt.Errorf("discourse: response has no topic_id: %s", resp.Body)
	}
	return &Topic{PostID: out.ID, TopicID: out.TopicID, Slug: out.TopicSlug, URL: c.TopicURL(out.TopicSlug, out.TopicID)}, nil
}

// TopicURL returns <forum>/t/<slug>/<id>. Discourse redirects a wrong or
// empty slug, so "-" stands in when the response has none.
func (c *Client) TopicURL(slug string, id int) string {
	base := c.Forum
	if base == "" {
		base = DefaultForum
	}
	if slug == "" {
		slug = "-"
	}
	return strings.TrimRight(base, "/") + "/t/" + url.PathEscape(slug) + "/" + strconv.Itoa(id)
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	resp, err := c.gw.Do(ctx, gateway.RoleDiscourse, gateway.Request{
		Path:   path,
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return wrap(err)
	}
	if err := json.Unmarshal(resp.Body, v); err != nil {
		return fmt.Errorf("discourse %s: unexpected response (%v): %s", path, err, resp.Body)
	}
	return nil
}

// wrap turns a forum 4xx/5xx with an errors array into a ForumError.
func wrap(err error) error {
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Status == 0 {
		return err
	}
	var out struct {
		Errors []string `json:"errors"`
	}
	if json.Unmarshal([]byte(ge.Body), &out) != nil || len(out.Errors) == 0 {
		return ge
	}
	return &ForumError{Status: ge.Status, Errors: out.Errors, Err: ge}
}
