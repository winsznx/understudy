package discourse

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := gateway.NewDirectory(nil)
	dir.Set(gateway.Connection{Role: gateway.RoleDiscourse, BaseURL: srv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Sleep = func(context.Context, time.Duration) error { return nil }
	return New(gw), &calls
}

func TestCurrentUser(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session/current.json" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, `{"current_user":{"id":42,"username":"owner","name":"Owner"}}`)
	})
	u, err := c.CurrentUser(context.Background())
	if err != nil || u.Username != "owner" {
		t.Fatalf("%+v %v", u, err)
	}
}

func TestCurrentUserAnonymous(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`)
	})
	if _, err := c.CurrentUser(context.Background()); err == nil {
		t.Fatal("anonymous session accepted")
	}
}

func TestHelpCategory(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		id         int
		fallback   bool
	}{
		{"by slug", `{"category_list":{"categories":[{"id":3,"name":"Announcements","slug":"announcements"},{"id":11,"name":"Questions / Help","slug":"questions-and-help"}]}}`, 11, false},
		{"by name", `{"category_list":{"categories":[{"id":19,"name":"questions / help","slug":"q"}]}}`, 19, false},
		{"fallback", `{"category_list":{"categories":[{"id":3,"name":"Announcements","slug":"announcements"}]}}`, FallbackHelpCategoryID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/categories.json" {
					t.Errorf("path %s", r.URL.Path)
				}
				io.WriteString(w, tc.body)
			})
			cat, err := c.HelpCategory(context.Background())
			if err != nil || cat.ID != tc.id || cat.Fallback != tc.fallback {
				t.Fatalf("%+v %v", cat, err)
			}
		})
	}
}

func TestCreateTopic(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || r.URL.Path != "/posts.json" || body["title"] != "Sprite mason froze" || body["raw"] != "report" || body["category"].(float64) != 11 {
			t.Errorf("%s %s %v", r.Method, r.URL.Path, body)
		}
		io.WriteString(w, `{"id":901,"topic_id":27999,"topic_slug":"sprite-mason-froze","post_number":1}`)
	})
	tp, err := c.CreateTopic(context.Background(), "Sprite mason froze", "report", 11)
	if err != nil || tp.URL != "https://community.fly.io/t/sprite-mason-froze/27999" || tp.PostID != 901 {
		t.Fatalf("%+v %v", tp, err)
	}
}

func TestCreateTopicErrorVerbatimNoRetry(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"action":"create_post","errors":["Title seems unclear, is it a complete sentence?","Body is too similar to what you recently posted"]}`)
	})
	_, err := c.CreateTopic(context.Background(), "x", "y", 11)
	var fe *ForumError
	if !errors.As(err, &fe) || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
	if fe.Error() != "Title seems unclear, is it a complete sentence? Body is too similar to what you recently posted" || gateway.StatusOf(err) != 422 {
		t.Fatalf("%q", fe.Error())
	}
}

func TestCreateTopic5xxNotRetried(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html>bad gateway</html>")
	})
	_, err := c.CreateTopic(context.Background(), "x", "y", 11)
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Body != "<html>bad gateway</html>" || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}

func TestTopicURLWithoutSlug(t *testing.T) {
	c := &Client{}
	if got := c.TopicURL("", 5); got != "https://community.fly.io/t/-/5" {
		t.Fatal(got)
	}
}
