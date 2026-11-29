package box

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
		// The live connector puts the API host under /2.0 and the upload host
		// under /upload; every request must use one of them.
		switch {
		case strings.HasPrefix(r.URL.Path, "/2.0/"):
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/2.0")
		case strings.HasPrefix(r.URL.Path, "/upload/"), strings.HasPrefix(r.URL.Path, "/api/2.0/"):
		default:
			t.Errorf("Box request %s %s has neither the /2.0 nor the /upload prefix", r.Method, r.URL.Path)
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := gateway.NewDirectory(nil)
	dir.Set(gateway.Connection{Role: gateway.RoleBox, BaseURL: srv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Sleep = func(context.Context, time.Duration) error { return nil }
	return New(gw), &calls
}

func TestSpriteFolder(t *testing.T) {
	got, err := SpriteFolder("mason", "sprite-a04a04b4-89ab-cdef-0123-456789abcdef")
	if err != nil || got != "mason__a04a04b4" {
		t.Fatalf("%s %v", got, err)
	}
	if got, _ := SpriteFolder("mason", "sprite-0123-4567-89ab"); got != "mason__01234567" {
		t.Fatalf("hyphens inside the first 8: %s", got)
	}
	for _, id := range []string{"sprite-abc123", "sprite-zz000000", ""} {
		if _, err := SpriteFolder("mason", id); err == nil {
			t.Errorf("id %q accepted", id)
		}
	}
}

func TestCurrentUserKeepsError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"type":"error","status":401,"code":"unauthorized"}`)
	})
	_, err := c.CurrentUser(context.Background())
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Status != 401 || !strings.Contains(ge.Body, "unauthorized") {
		t.Fatalf("err %v", err)
	}
}

func TestEnsureFolderPathHandlesConflict(t *testing.T) {
	var mu sync.Mutex
	var creates []string
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/folders" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Name   string `json:"name"`
			Parent struct {
				ID string `json:"id"`
			} `json:"parent"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		creates = append(creates, body.Parent.ID+"/"+body.Name)
		mu.Unlock()
		switch body.Name {
		case "Understudy":
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"type":"error","status":409,"code":"item_name_in_use","context_info":{"conflicts":[{"type":"folder","id":"111","name":"Understudy"}]},"message":"Item with the same name already exists"}`)
		case "mason__a04a04b4":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"type":"folder","id":"222","name":"mason__a04a04b4"}`)
		case "saves":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"type":"folder","id":"333","name":"saves"}`)
		}
	})
	id, err := c.EnsureFolderPath(context.Background(), "/Understudy/mason__a04a04b4/saves")
	if err != nil || id != "333" {
		t.Fatalf("%s %v", id, err)
	}
	if strings.Join(creates, ",") != "0/Understudy,111/mason__a04a04b4,222/saves" {
		t.Fatalf("creates %v", creates)
	}
	before := calls.Load()
	if id, err := c.EnsureFolderPath(context.Background(), "/Understudy/mason__a04a04b4"); err != nil || id != "222" || calls.Load() != before {
		t.Fatalf("cache miss: %s %v %d", id, err, calls.Load()-before)
	}
	if _, err := c.EnsureFolderPath(context.Background(), "Understudy/../x"); err == nil {
		t.Fatal("unclean path accepted")
	}
}

func TestEnsureFolderPathConflictWithoutIDKeepsError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"type":"error","status":409,"code":"item_name_in_use","context_info":{"conflicts":[{"type":"file","id":"9","name":"Understudy"}]}}`)
	})
	_, err := c.EnsureFolderPath(context.Background(), "/Understudy")
	if gateway.StatusOf(err) != http.StatusConflict {
		t.Fatalf("err %v", err)
	}
}

func TestEnsureFolderPathRebuildsStaleCache(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string `json:"name"`
			Parent struct {
				ID string `json:"id"`
			} `json:"parent"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.Parent.ID == "stale" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"error","status":404,"code":"not_found"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"type":"folder","id":"f%d","name":%q}`, n.Add(1), body.Name)
	})
	c.remember("/Understudy", "stale")
	id, err := c.EnsureFolderPath(context.Background(), "/Understudy/x")
	if err != nil || id != "f2" {
		t.Fatalf("%s %v", id, err)
	}
}

func TestListFolderPaginates(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/folders/42/items" || r.URL.Query().Get("limit") != "1000" {
			t.Errorf("%s %s", r.URL.Path, r.URL.RawQuery)
		}
		switch r.URL.Query().Get("offset") {
		case "0":
			io.WriteString(w, `{"total_count":3,"entries":[{"type":"file","id":"1","name":"a","size":10},{"type":"file","id":"2","name":"b","size":20}]}`)
		case "2":
			io.WriteString(w, `{"total_count":3,"entries":[{"type":"folder","id":"3","name":"c"}]}`)
		default:
			t.Errorf("offset %s", r.URL.Query().Get("offset"))
		}
	})
	items, err := c.ListFolder(context.Background(), "42")
	if err != nil || len(items) != 3 || calls.Load() != 2 || items[2].Type != TypeFolder {
		t.Fatalf("%+v %v %d", items, err, calls.Load())
	}
}

func folderHandler(t *testing.T, tree map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/folders/"), "/items")
		body, ok := tree[id]
		if !ok {
			t.Errorf("unexpected list of %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, body)
	}
}

func TestFindPath(t *testing.T) {
	c, _ := newTestClient(t, folderHandler(t, map[string]string{
		"0":  `{"total_count":2,"entries":[{"type":"folder","id":"5","name":"Other"},{"type":"folder","id":"10","name":"Understudy"}]}`,
		"10": `{"total_count":1,"entries":[{"type":"file","id":"77","name":"index.json","size":512,"sha1":"abc"}]}`,
	}))
	it, err := c.FindPath(context.Background(), "/Understudy/index.json")
	if err != nil || it.ID != "77" || it.Size != 512 {
		t.Fatalf("%+v %v", it, err)
	}
	if _, err := c.FindPath(context.Background(), "/Understudy/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := c.FindPath(context.Background(), "/Understudy/index.json/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("file as folder: %v", err)
	}
}

type uploadSeen struct {
	path, attrs, fileName, md5 string
	data                       []byte
	partOrder                  []string
}

func readUpload(t *testing.T, r *http.Request) uploadSeen {
	t.Helper()
	s := uploadSeen{path: r.URL.Path, md5: r.Header.Get("Content-MD5")}
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		t.Errorf("content type: %v", err)
		return s
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("multipart: %v", err)
			return s
		}
		b, _ := io.ReadAll(p)
		s.partOrder = append(s.partOrder, p.FormName())
		switch p.FormName() {
		case "attributes":
			s.attrs = string(b)
		case "file":
			s.fileName = p.FileName()
			s.data = b
		}
	}
	return s
}

func TestUpload(t *testing.T) {
	var seen uploadSeen
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		seen = readUpload(t, r)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"total_count":1,"entries":[{"type":"file","id":"900","name":"00000002.tar.zst","size":5}]}`)
	})
	it, err := c.Upload(context.Background(), "333", "00000002.tar.zst", []byte("hello"))
	if err != nil || it.ID != "900" {
		t.Fatalf("%+v %v", it, err)
	}
	if seen.path != "/upload/files/content" {
		t.Fatalf("path %s", seen.path)
	}
	if strings.Join(seen.partOrder, ",") != "attributes,file" {
		t.Fatalf("part order %v", seen.partOrder)
	}
	if seen.attrs != `{"name":"00000002.tar.zst","parent":{"id":"333"}}` || string(seen.data) != "hello" || seen.fileName != "00000002.tar.zst" {
		t.Fatalf("%+v", seen)
	}
	if seen.md5 != sha1Hex([]byte("hello")) {
		t.Fatalf("Content-MD5 %q", seen.md5)
	}
}

func TestUploadPrefixConfigurable(t *testing.T) {
	var path string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		io.WriteString(w, `{"entries":[{"type":"file","id":"1","name":"x"}]}`)
	})
	c.UploadPrefix = "/api/2.0/"
	if _, err := c.UploadVersion(context.Background(), "55", "index.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if path != "/api/2.0/files/55/content" {
		t.Fatalf("path %s", path)
	}
}

func TestUploadRetryConflictWithSameHashSucceeds(t *testing.T) {
	data := []byte("part bytes")
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"type":"error","status":409,"code":"item_name_in_use","context_info":{"conflicts":{"type":"file","id":"901","name":"part-001.tar.zst","sha1":%q}}}`, sha1Hex(data))
	})
	it, err := c.Upload(context.Background(), "333", "part-001.tar.zst", data)
	if err != nil || it.ID != "901" {
		t.Fatalf("%+v %v", it, err)
	}
}

func TestUploadConflictWithOtherContentFails(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"type":"error","status":409,"code":"item_name_in_use","context_info":{"conflicts":{"type":"file","id":"901","name":"x","sha1":"0000"}}}`)
	})
	if _, err := c.Upload(context.Background(), "333", "x", []byte("new")); gateway.StatusOf(err) != http.StatusConflict {
		t.Fatalf("err %v", err)
	}
}

func TestPutFallsBackToNewVersion(t *testing.T) {
	var paths []string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		s := readUpload(t, r)
		if r.URL.Path == "/upload/files/content" {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"type":"error","status":409,"context_info":{"conflicts":{"type":"file","id":"700","name":"index.json","sha1":"old"}}}`)
			return
		}
		if s.attrs != `{"name":"index.json"}` || string(s.data) != `{"saves":[]}` {
			t.Errorf("version upload %+v", s)
		}
		io.WriteString(w, `{"total_count":1,"entries":[{"type":"file","id":"700","name":"index.json"}]}`)
	})
	it, err := c.Put(context.Background(), "222", "index.json", []byte(`{"saves":[]}`))
	if err != nil || it.ID != "700" {
		t.Fatalf("%+v %v", it, err)
	}
	if strings.Join(paths, ",") != "/upload/files/content,/upload/files/700/content" {
		t.Fatalf("paths %v", paths)
	}
}

func TestUploadSizeGuard(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	if _, err := c.Upload(context.Background(), "1", "big", make([]byte, MaxUpload+1)); err == nil || !strings.Contains(err.Error(), "50 MiB") {
		t.Fatalf("err %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("oversized upload reached the network")
	}
}

func TestDownload(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files/900/content" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, "tar bytes")
	})
	rc, err := c.Download(context.Background(), "900")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil || string(b) != "tar bytes" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestDownloadRefusesDeclaredOversize(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(MaxDownload+1))
		w.WriteHeader(http.StatusOK)
	})
	if _, err := c.Download(context.Background(), "900"); err == nil || !strings.Contains(err.Error(), "64 MiB") {
		t.Fatalf("err %v", err)
	}
}

func TestCappedReaderStopsPastLimit(t *testing.T) {
	r := &cappedReader{rc: io.NopCloser(bytes.NewReader(make([]byte, 11))), left: 10, id: "x"}
	if _, err := io.ReadAll(r); err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("err %v", err)
	}
	exact := &cappedReader{rc: io.NopCloser(bytes.NewReader(make([]byte, 10))), left: 10, id: "x"}
	if b, err := io.ReadAll(exact); err != nil || len(b) != 10 {
		t.Fatalf("exact: %d %v", len(b), err)
	}
}

func TestDownloadKeepsError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"type":"error","status":404,"code":"not_found","message":"Not Found"}`)
	})
	_, err := c.Download(context.Background(), "900")
	var ge *gateway.Error
	if !errors.As(err, &ge) || !strings.Contains(ge.Body, "not_found") {
		t.Fatalf("err %v", err)
	}
}

func TestCheckDeletable(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	allowed := []string{
		"/Understudy/mason__a04a04b4/saves/00000002.tar.zst",
		"/Understudy/mason__a04a04b4/saves/base-00000001",
		"/Understudy/mason__a04a04b4/saves/base-00000001/part-001.tar.zst",
		"/Understudy/_keeper/state-2026-11-28T14-00-00Z.sqlite",
	}
	refused := []string{
		"/Understudy",
		"/Understudy/mason__a04a04b4",
		"/Understudy/mason__a04a04b4/saves",
		"/Understudy/mason__a04a04b4/index.json",
		"/Understudy/mason__a04a04b4/STATE.md",
		"/Understudy/mason__a04a04b4/env/manifest-000007.json",
		"/Understudy/mason__a04a04b4/incidents/2026-11-28T14-02-19Z/INCIDENT.md",
		"/Understudy/mason/saves/00000002.tar.zst",
		"/Understudy/mason__A04A04B4/saves/00000002.tar.zst",
		"/Understudy/_keeper",
		"/Other/mason__a04a04b4/saves/00000002.tar.zst",
		"/Understudy/mason__a04a04b4/saves/../index.json",
		"Understudy/_keeper/x",
		"/",
	}
	for _, p := range allowed {
		if err := c.CheckDeletable(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	for _, p := range refused {
		var re *RefusedDeleteError
		if err := c.CheckDeletable(p); !errors.As(err, &re) {
			t.Errorf("%s allowed", p)
		}
	}
}

func TestDeleteRefusesBeforeNetwork(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	err := c.Delete(context.Background(), TypeFile, "77", "/Understudy/mason__a04a04b4/index.json")
	var re *RefusedDeleteError
	if !errors.As(err, &re) || calls.Load() != 0 {
		t.Fatalf("err %v, %d calls", err, calls.Load())
	}
}

func TestDeleteChecksResolvedPath(t *testing.T) {
	var deleted []string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files/91":
			io.WriteString(w, `{"type":"file","id":"91","name":"00000002.tar.zst","path_collection":{"total_count":4,"entries":[{"type":"folder","id":"0","name":"All Files"},{"type":"folder","id":"10","name":"Understudy"},{"type":"folder","id":"20","name":"mason__a04a04b4"},{"type":"folder","id":"30","name":"saves"}]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/files/92":
			io.WriteString(w, `{"type":"file","id":"92","name":"index.json","path_collection":{"entries":[{"type":"folder","id":"0","name":"All Files"},{"type":"folder","id":"10","name":"Understudy"},{"type":"folder","id":"20","name":"mason__a04a04b4"}]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/folders/31":
			io.WriteString(w, `{"type":"folder","id":"31","name":"base-00000001","path_collection":{"entries":[{"type":"folder","id":"0","name":"All Files"},{"type":"folder","id":"10","name":"Understudy"},{"type":"folder","id":"20","name":"mason__a04a04b4"},{"type":"folder","id":"30","name":"saves"}]}}`)
		case r.Method == http.MethodDelete:
			deleted = append(deleted, r.URL.Path+"?"+r.URL.RawQuery)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.Background()
	if err := c.Delete(ctx, TypeFile, "91", "/Understudy/mason__a04a04b4/saves/00000002.tar.zst"); err != nil {
		t.Fatal(err)
	}
	err := c.Delete(ctx, TypeFile, "92", "/Understudy/mason__a04a04b4/saves/00000003.tar.zst")
	var re *RefusedDeleteError
	if !errors.As(err, &re) || !strings.Contains(re.Reason, "/Understudy/mason__a04a04b4/index.json") {
		t.Fatalf("mismatched id err %v", err)
	}
	if err := c.Delete(ctx, TypeFolder, "31", "/Understudy/mason__a04a04b4/saves/base-00000001"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(deleted, ",") != "/files/91?,/folders/31?recursive=true" {
		t.Fatalf("deleted %v", deleted)
	}
}

func TestUsage(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/folders/0/items":
			io.WriteString(w, `{"total_count":1,"entries":[{"type":"folder","id":"10","name":"Understudy"}]}`)
		case "/folders/10":
			io.WriteString(w, `{"type":"folder","id":"10","size":123456789}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	n, err := c.Usage(context.Background())
	if err != nil || n != 123456789 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestUsageNoRootYet(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"total_count":0,"entries":[]}`)
	})
	if n, err := c.Usage(context.Background()); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}
