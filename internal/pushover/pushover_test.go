package pushover

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/winsznx/understudy/internal/gateway"
)

const fakeUser = "ufakeuserkey000000000000000000"

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32, *[]time.Duration) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := gateway.NewDirectory(nil)
	dir.Set(gateway.Connection{Role: gateway.RolePushover, BaseURL: srv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Sleep = func(context.Context, time.Duration) error { return nil }
	c := New(gw)
	var mu sync.Mutex
	var sleeps []time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
		return nil
	}
	return c, &calls, &sleeps
}

func TestSendForm(t *testing.T) {
	var form url.Values
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/1/messages.json" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("%s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		b, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(b))
		io.WriteString(w, `{"status":1,"request":"5042853c-402d-4a18-abcb-168734a801de"}`)
	})
	res, err := c.Send(context.Background(), Message{
		User:     fakeUser,
		Title:    "mason may be frozen",
		Message:  "Jev says frozen 71%. Two checks failed. Step in now?",
		URL:      "https://understudy-keeper.sprites.app/s/mason",
		URLTitle: "Open Understudy",
		Priority: PriorityHigh,
	})
	if err != nil || res.Request != "5042853c-402d-4a18-abcb-168734a801de" || res.Tries != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if form.Get("user") != fakeUser || form.Get("priority") != "1" || form.Get("url_title") != "Open Understudy" || form.Get("token") != "" {
		t.Fatalf("form %v", form)
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("short", 10); got != "short" {
		t.Fatal(got)
	}
	got := Truncate(strings.Repeat("é", 300), MaxTitle)
	if utf8.RuneCountInString(got) != MaxTitle || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Fatalf("%d runes", utf8.RuneCountInString(got))
	}
	if got := Truncate("hello world", 7); got != "hello…" {
		t.Fatalf("%q", got)
	}
}

func TestSendEnforcesLimits(t *testing.T) {
	var form url.Values
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(b))
		io.WriteString(w, `{"status":1,"request":"r"}`)
	})
	res, err := c.Send(context.Background(), Message{
		User:     fakeUser,
		Title:    strings.Repeat("t", 400),
		Message:  strings.Repeat("m", 2000),
		URL:      "https://example.com/" + strings.Repeat("u", 600),
		URLTitle: strings.Repeat("x", 200),
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(form.Get("title")); n != MaxTitle {
		t.Errorf("title %d", n)
	}
	if n := utf8.RuneCountInString(form.Get("message")); n != MaxMessage {
		t.Errorf("message %d", n)
	}
	if form.Has("url") || form.Has("url_title") || !res.DroppedURL {
		t.Errorf("oversized url sent: %v", form)
	}
	res, err = c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m", URL: "https://k.sprites.app", URLTitle: strings.Repeat("x", 200)})
	if err != nil || res.DroppedURL {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(form.Get("url_title")); n != MaxURLTitle {
		t.Errorf("url_title %d", n)
	}
}

func TestSendNeverRetries4xx(t *testing.T) {
	c, calls, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"user":"invalid","errors":["user identifier is not a valid user, group, or subscribed user key, see https://pushover.net/api#identifiers"],"status":0,"request":"req-400"}`)
	})
	_, err := c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Request != "req-400" || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
	if ae.Errors[0] != "user identifier is not a valid user, group, or subscribed user key, see https://pushover.net/api#identifiers" {
		t.Fatalf("errors %v", ae.Errors)
	}
	if gateway.StatusOf(err) != 400 {
		t.Fatal("gateway error not reachable")
	}
}

func TestSendRetries5xxThreeTimesWithBackoff(t *testing.T) {
	c, calls, sleeps := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "down")
	})
	c.Backoff = time.Second
	_, err := c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m"})
	if gateway.StatusOf(err) != 503 || calls.Load() != 4 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}
	if len(*sleeps) != 3 {
		t.Fatalf("sleeps %v", *sleeps)
	}
	for i, d := range *sleeps {
		if d != want[i] {
			t.Fatalf("sleeps %v, want %v", *sleeps, want)
		}
	}
}

func TestSendRecoversAfter5xx(t *testing.T) {
	var n atomic.Int32
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		io.WriteString(w, `{"status":1,"request":"r2"}`)
	})
	res, err := c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m"})
	if err != nil || res.Request != "r2" || res.Tries != 2 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestSendMonthlyLimit(t *testing.T) {
	c, calls, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Limit-App-Reset", "1767225600")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"status":0,"errors":["application has exceeded its message limit"]}`)
	})
	_, err := c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m"})
	var le *MonthlyLimitError
	if !errors.As(err, &le) || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
	if !le.ResetAt.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("reset %s", le.ResetAt)
	}
}

func TestQuietHoursSuppressPriorityZeroOnly(t *testing.T) {
	c, calls, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":1,"request":"r"}`)
	})
	c.Quiet = func(time.Time) bool { return true }
	res, err := c.Send(context.Background(), Message{User: fakeUser, Title: "mason is answering again", Message: "Nothing moved.", Priority: PriorityNormal})
	if err != nil || !res.Suppressed || calls.Load() != 0 {
		t.Fatalf("%+v %v %d", res, err, calls.Load())
	}
	res, err = c.Send(context.Background(), Message{User: fakeUser, Title: "mason froze.", Message: "m", Priority: PriorityHigh})
	if err != nil || res.Suppressed || calls.Load() != 1 {
		t.Fatalf("%+v %v %d", res, err, calls.Load())
	}
	res, err = c.Send(context.Background(), Message{User: fakeUser, Title: "low", Message: "m", Priority: -1})
	if err != nil || res.Suppressed || calls.Load() != 2 {
		t.Fatalf("%+v %v %d", res, err, calls.Load())
	}
}

func TestSendRejectsEmergencyPriority(t *testing.T) {
	c, calls, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	if _, err := c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m", Priority: 2}); err == nil || calls.Load() != 0 {
		t.Fatalf("err %v", err)
	}
}

func TestAtMostTwoConcurrent(t *testing.T) {
	var inflight, peak atomic.Int32
	release := make(chan struct{})
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := inflight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		inflight.Add(-1)
		io.WriteString(w, `{"status":1,"request":"r"}`)
	})
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Send(context.Background(), Message{User: fakeUser, Title: "t", Message: "m", Priority: 1}); err != nil {
				t.Error(err)
			}
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for inflight.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("peak concurrency %d", peak.Load())
	}
}

func TestValidateUserAndLimits(t *testing.T) {
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/users/validate.json":
			b, _ := io.ReadAll(r.Body)
			if string(b) != "user="+fakeUser {
				t.Errorf("body %s", b)
			}
			io.WriteString(w, `{"status":1,"group":0,"devices":["iphone"],"licenses":["iOS"],"request":"v1"}`)
		case "/1/apps/limits.json":
			if r.Method != http.MethodGet {
				t.Errorf("method %s", r.Method)
			}
			io.WriteString(w, `{"limit":10000,"remaining":7496,"reset":1393653600,"status":1,"request":"l1"}`)
		}
	})
	v, err := c.ValidateUser(context.Background(), fakeUser)
	if err != nil || v.Devices[0] != "iphone" {
		t.Fatalf("%+v %v", v, err)
	}
	l, err := c.Limits(context.Background())
	if err != nil || l.Remaining != 7496 || l.ResetAt.Unix() != 1393653600 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestValidateUserInvalid(t *testing.T) {
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"user":"invalid","errors":["user key is invalid"],"status":0,"request":"v2"}`)
	})
	_, err := c.ValidateUser(context.Background(), fakeUser)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Error() != "pushover 400: user key is invalid" {
		t.Fatalf("err %v", err)
	}
}
