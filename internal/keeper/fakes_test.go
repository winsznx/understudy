package keeper

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

func TestMain(m *testing.M) {
	remotePollEvery = time.Millisecond
	manifestWait = 0
	stepInBackoff = time.Millisecond
	wakeRetryAfter = time.Millisecond
	os.Exit(m.Run())
}

// fakeSprite is one Sprite in the fake Sprites API.
type fakeSprite struct {
	ID          string
	Name        string
	Labels      []string
	URLAuth     string
	Files       map[string][]byte
	Dirs        map[string]bool
	Services    map[string]sprites.ServiceRequest
	Checkpoints []sprites.Checkpoint
	// Frozen makes exec and checkpoint calls fail like a frozen Sprite's.
	Frozen bool
}

// fakeSprites is an httptest Sprites API. Exec understands the handful of
// commands the keeper sends and plays the helper's part for restore,
// manifest and rebuild.
type fakeSprites struct {
	mu      sync.Mutex
	sprites map[string]*fakeSprite
	log     []string
	nextID  int
	// restore returns the helper's result-file JSON for a restore run.
	restore func(sprite string, args []string) restoreResult
	// failDelete makes DELETE of a Sprite answer 500.
	failDelete bool
}

func newFakeSprites() *fakeSprites {
	return &fakeSprites{sprites: map[string]*fakeSprite{}, restore: func(string, []string) restoreResult {
		return restoreResult{RestoredSeq: 1, Files: 1904, Bytes: 1 << 20}
	}}
}

func (f *fakeSprites) add(name string, labels ...string) *fakeSprite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addLocked(name, labels)
}

func (f *fakeSprites) addLocked(name string, labels []string) *fakeSprite {
	f.nextID++
	s := &fakeSprite{
		ID: fmt.Sprintf("sprite-%08x-aaaa", 0xa04a0000+f.nextID), Name: name, Labels: append([]string{}, labels...), URLAuth: "sprite",
		Files: map[string][]byte{}, Dirs: map[string]bool{}, Services: map[string]sprites.ServiceRequest{},
	}
	f.sprites[name] = s
	return s
}

func (f *fakeSprites) get(name string) *fakeSprite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sprites[name]
}

func (f *fakeSprites) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.log...)
}

func (f *fakeSprites) labels(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.sprites[name]; s != nil {
		return append([]string{}, s.Labels...)
	}
	return nil
}

func (s *fakeSprite) json() sprites.Sprite {
	return sprites.Sprite{
		ID: s.ID, Name: s.Name, Organization: "personal", URL: "https://" + s.Name + ".sprites.app", Status: "running",
		Labels: s.Labels, URLSettings: &sprites.URLSettings{Auth: s.URLAuth}, Version: "v1.2.3",
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeSprites) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := r.Method + " " + r.URL.Path
	if cmd := r.URL.Query()["cmd"]; len(cmd) > 0 {
		entry += " " + strings.Join(cmd, " ")
	}
	f.log = append(f.log, entry)

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/v1/usage":
		writeJSON(w, 200, map[string]any{"usage": []any{}})
	case r.URL.Path == "/v1/sprites" && r.Method == http.MethodGet:
		var out []sprites.Sprite
		for _, s := range f.sprites {
			if strings.HasPrefix(s.Name, r.URL.Query().Get("prefix")) {
				out = append(out, s.json())
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		writeJSON(w, 200, map[string]any{"name": "personal", "sprites": out, "has_more": false, "running": len(out)})
	case r.URL.Path == "/v1/sprites" && r.Method == http.MethodPost:
		var req sprites.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if f.sprites[req.Name] != nil {
			writeJSON(w, 409, map[string]string{"error": "name taken"})
			return
		}
		writeJSON(w, 201, f.addLocked(req.Name, req.Labels).json())
	case len(parts) >= 3 && parts[0] == "v1" && parts[1] == "sprites":
		s := f.sprites[parts[2]]
		if s == nil {
			writeJSON(w, 404, map[string]string{"error": "sprite not found"})
			return
		}
		f.sprite(w, r, s, parts[3:])
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeSprites) sprite(w http.ResponseWriter, r *http.Request, s *fakeSprite, rest []string) {
	if len(rest) == 0 {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, s.json())
		case http.MethodPut:
			var body struct {
				URLSettings *sprites.URLSettingsRequest `json:"url_settings"`
				Labels      []string                    `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Labels != nil {
				s.Labels = body.Labels
			}
			if body.URLSettings != nil && body.URLSettings.Auth != "" {
				s.URLAuth = body.URLSettings.Auth
			}
			writeJSON(w, 200, s.json())
		case http.MethodDelete:
			if f.failDelete {
				writeJSON(w, 500, map[string]string{"error": "delete failed"})
				return
			}
			delete(f.sprites, s.Name)
			w.WriteHeader(204)
		}
		return
	}
	switch rest[0] {
	case "exec":
		if s.Frozen {
			http.Error(w, "timeout waiting for sprite", http.StatusBadGateway)
			return
		}
		out, code := f.exec(s, r.URL.Query()["cmd"])
		w.Header().Set("X-Exit-Code", strconv.Itoa(code))
		w.WriteHeader(200)
		_, _ = io.WriteString(w, out)
	case "fs":
		p := r.URL.Query().Get("path")
		if rest[1] == "write" {
			b, _ := io.ReadAll(r.Body)
			s.Files[p] = b
			writeJSON(w, 200, sprites.WriteResult{Path: p, Size: int64(len(b)), Mode: r.URL.Query().Get("mode")})
			return
		}
		b, ok := s.Files[p]
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no such file"})
			return
		}
		_, _ = w.Write(b)
	case "services":
		if len(rest) == 1 {
			var out []sprites.Service
			for name, svc := range s.Services {
				out = append(out, sprites.Service{Name: name, Cmd: svc.Cmd, Args: svc.Args, Needs: svc.Needs, Env: svc.Env})
			}
			writeJSON(w, 200, out)
			return
		}
		if len(rest) == 2 && r.Method == http.MethodPut {
			var req sprites.ServiceRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			s.Services[rest[1]] = req
			writeJSON(w, 200, sprites.Service{Name: rest[1], Cmd: req.Cmd, Args: req.Args, Needs: req.Needs})
			return
		}
		_, _ = io.WriteString(w, `{"type":"complete"}`+"\n")
	case "checkpoint":
		if s.Frozen {
			http.Error(w, "sprite isn't responding", http.StatusServiceUnavailable)
			return
		}
		var body struct {
			Comment string `json:"comment"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := fmt.Sprintf("v%d", len(s.Checkpoints)+1)
		s.Checkpoints = append(s.Checkpoints, sprites.Checkpoint{ID: id, Comment: body.Comment, CreateTime: time.Now()})
		_, _ = io.WriteString(w, `{"type":"complete","data":"Checkpoint `+id+` created successfully"}`+"\n")
	case "checkpoints":
		writeJSON(w, 200, s.Checkpoints)
	default:
		http.NotFound(w, r)
	}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeSprites) exec(s *fakeSprite, argv []string) (string, int) {
	if len(argv) == 0 {
		return "", 2
	}
	switch argv[0] {
	case "uname":
		return "x86_64\n", 0
	case "sha256sum":
		b, ok := s.Files[argv[1]]
		if !ok {
			return "", 1
		}
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:]) + "  " + argv[1] + "\n", 0
	case "mv":
		from, to := argv[len(argv)-2], argv[len(argv)-1]
		b, ok := s.Files[from]
		if !ok {
			return "", 1
		}
		s.Files[to] = b
		delete(s.Files, from)
		return "", 0
	case "rm":
		for _, p := range argv[2:] {
			delete(s.Files, p)
		}
		return "", 0
	case "pgrep":
		return "", 1
	case "sh":
		var out strings.Builder
		for _, d := range argv[4:] {
			if s.Dirs[d] {
				out.WriteString(d + "\n")
			}
		}
		return out.String(), 0
	case "bash":
		helper := argv[4:]
		if len(helper) > 1 && helper[1] == "restore" {
			res := f.restore(s.Name, helper)
			prog, _ := json.Marshal(restoreProgress{FilesDone: res.Files, FilesTotal: res.Files, Seq: res.RestoredSeq})
			s.Files[flagValue(helper, "--progress-file")] = prog
			out, _ := json.Marshal(res)
			s.Files[flagValue(helper, "--result-file")] = out
			if res.Error == "" {
				s.Dirs[claudeSessionsDir] = true
			}
		}
		return "", 0
	case proto.HelperPath:
		switch argv[1] {
		case "manifest":
			return "{}", 0
		case "rebuild":
			return "/home/sprite/app/node_modules (npm ci)\n", 0
		}
		return "", 0
	}
	return "", 0
}

// boxItem is one file or folder in the fake Box.
type boxItem struct {
	ID, Type, Name, Parent string
	Data                   []byte
}

// fakeBox is an httptest Box API with the upload host under /upload.
type fakeBox struct {
	mu    sync.Mutex
	items map[string]*boxItem
	next  int
	log   []string
	// noDelete answers DELETE the way the live Box connector does.
	noDelete bool
}

func newFakeBox() *fakeBox {
	return &fakeBox{items: map[string]*boxItem{"0": {ID: "0", Type: "folder", Name: "All Files"}}}
}

func (b *fakeBox) child(parent, name string) *boxItem {
	for _, it := range b.items {
		if it.Parent == parent && it.Name == name && it.ID != "0" {
			return it
		}
	}
	return nil
}

func (b *fakeBox) create(parent, typ, name string, data []byte) *boxItem {
	b.next++
	it := &boxItem{ID: strconv.Itoa(1000 + b.next), Type: typ, Name: name, Parent: parent, Data: data}
	b.items[it.ID] = it
	return it
}

// put creates a file at an absolute path, with its folders.
func (b *fakeBox) put(p string, data []byte) *boxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	parts := strings.Split(strings.Trim(p, "/"), "/")
	parent := "0"
	for _, name := range parts[:len(parts)-1] {
		c := b.child(parent, name)
		if c == nil {
			c = b.create(parent, "folder", name, nil)
		}
		parent = c.ID
	}
	return b.create(parent, "file", parts[len(parts)-1], data)
}

// find returns the item at an absolute path, or nil.
func (b *fakeBox) find(p string) *boxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.items["0"]
	for _, name := range strings.Split(strings.Trim(p, "/"), "/") {
		if cur = b.child(cur.ID, name); cur == nil {
			return nil
		}
	}
	return cur
}

func (b *fakeBox) children(p string) []string {
	it := b.find(p)
	if it == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, c := range b.items {
		if c.Parent == it.ID && c.ID != "0" {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

func (b *fakeBox) itemJSON(it *boxItem) map[string]any {
	var chain []map[string]any
	for p := it.Parent; p != ""; {
		par := b.items[p]
		chain = append([]map[string]any{{"type": "folder", "id": par.ID, "name": par.Name}}, chain...)
		p = par.Parent
	}
	sum := sha1.Sum(it.Data)
	return map[string]any{
		"type": it.Type, "id": it.ID, "name": it.Name, "size": len(it.Data), "sha1": hex.EncodeToString(sum[:]),
		"path_collection": map[string]any{"entries": chain},
	}
}

func (b *fakeBox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.URL.Path = strings.TrimPrefix(r.URL.Path, "/2.0")
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, r.Method+" "+r.URL.Path)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/users/me":
		writeJSON(w, 200, map[string]any{"id": "1"})
	case r.URL.Path == "/folders" && r.Method == http.MethodPost:
		var body struct {
			Name   string `json:"name"`
			Parent struct {
				ID string `json:"id"`
			} `json:"parent"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if c := b.child(body.Parent.ID, body.Name); c != nil {
			writeJSON(w, 409, map[string]any{"context_info": map[string]any{"conflicts": []any{b.itemJSON(c)}}})
			return
		}
		writeJSON(w, 201, b.itemJSON(b.create(body.Parent.ID, "folder", body.Name, nil)))
	case parts[0] == "upload":
		b.upload(w, r, parts[1:])
	case len(parts) >= 2 && (parts[0] == "folders" || parts[0] == "files"):
		it := b.items[parts[1]]
		if it == nil {
			writeJSON(w, 404, map[string]string{"code": "not_found"})
			return
		}
		switch {
		case r.Method == http.MethodDelete && b.noDelete:
			writeJSON(w, 403, map[string]string{"error": "endpoint is not supported by the Box connector"})
		case r.Method == http.MethodDelete:
			b.remove(it.ID)
			w.WriteHeader(204)
		case len(parts) == 3 && parts[2] == "items":
			var entries []map[string]any
			if r.URL.Query().Get("offset") == "0" {
				for _, c := range b.items {
					if c.Parent == it.ID && c.ID != "0" {
						entries = append(entries, b.itemJSON(c))
					}
				}
			}
			writeJSON(w, 200, map[string]any{"total_count": len(entries), "entries": entries})
		case len(parts) == 3 && parts[2] == "content":
			_, _ = w.Write(it.Data)
		default:
			writeJSON(w, 200, b.itemJSON(it))
		}
	default:
		http.NotFound(w, r)
	}
}

func (b *fakeBox) remove(id string) {
	for _, c := range b.items {
		if c.Parent == id {
			b.remove(c.ID)
		}
	}
	delete(b.items, id)
}

func (b *fakeBox) upload(w http.ResponseWriter, r *http.Request, parts []string) {
	_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	mr := multipart.NewReader(r.Body, params["boundary"])
	var attrs struct {
		Name   string `json:"name"`
		Parent struct {
			ID string `json:"id"`
		} `json:"parent"`
	}
	var data []byte
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		body, _ := io.ReadAll(p)
		if p.FormName() == "attributes" {
			_ = json.Unmarshal(body, &attrs)
		} else {
			data = body
		}
	}
	if len(parts) == 3 {
		it := b.items[parts[1]]
		it.Data = data
		writeJSON(w, 201, map[string]any{"entries": []any{b.itemJSON(it)}})
		return
	}
	if c := b.child(attrs.Parent.ID, attrs.Name); c != nil {
		writeJSON(w, 409, map[string]any{"context_info": map[string]any{"conflicts": b.itemJSON(c)}})
		return
	}
	writeJSON(w, 201, map[string]any{"entries": []any{b.itemJSON(b.create(attrs.Parent.ID, "file", attrs.Name, data))}})
}

// harness is a keeper wired to the fakes and a real store.
type harness struct {
	t  *testing.T
	k  *Keeper
	sp *fakeSprites
	bx *fakeBox
}

var helperBuild = []byte("#!/bin/sh\necho fake understudy-helper\n")

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	sp, bx := newFakeSprites(), newFakeBox()
	spSrv, bxSrv := httptest.NewServer(sp), httptest.NewServer(bx)
	t.Cleanup(spSrv.Close)
	t.Cleanup(bxSrv.Close)
	dir := gateway.NewDirectory(nil)
	dir.Set(gateway.Connection{Role: gateway.RoleSprites, BaseURL: spSrv.URL, Connected: true})
	dir.Set(gateway.Connection{Role: gateway.RoleBox, BaseURL: bxSrv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Attempts = 1
	gw.Base = spSrv.URL
	gw.Sleep = func(context.Context, time.Duration) error { return nil }

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "keeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Config{
		DataDir: t.TempDir(), BoxRoot: box.DefaultRoot, KeeperName: "understudy-keeper",
		PublicURL: "https://understudy-keeper.sprites.app", DefaultSaveInterval: 30 * time.Second, OllamaModel: "test-model",
	}
	if err := os.MkdirAll(cfg.BinDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.WriteFile(filepath.Join(cfg.BinDir(), "understudy-helper-linux-"+arch), helperBuild, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	k, err := New(cfg, Deps{Store: st, Gateway: gw, Sprites: sprites.New(gw), Box: box.New(gw)},
		Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.work.Wait)
	return &harness{t: t, k: k, sp: sp, bx: bx}
}

// wait blocks until every background job the keeper started has ended.
func (h *harness) wait() { h.k.work.Wait() }

func (h *harness) sprite(name string) store.WatchedSprite {
	h.t.Helper()
	ws, err := h.k.Store.WatchedSpriteByName(context.Background(), name)
	if err != nil {
		h.t.Fatalf("watched sprite %s: %v", name, err)
	}
	return ws
}

func (h *harness) events(ws store.WatchedSprite, kind string) []store.Event {
	h.t.Helper()
	evs, err := h.k.Store.SpriteEventsBetween(context.Background(), ws.ID, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		h.t.Fatal(err)
	}
	var out []store.Event
	for _, e := range evs {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// watched watches a Sprite and gives it a manifest and a complete base
// save, then waits for the standby build and the first rehearsal.
func (h *harness) watched(name string, m proto.EnvManifest) store.WatchedSprite {
	h.t.Helper()
	ctx := context.Background()
	if err := h.k.Watch(ctx, watchRequest(name)); err != nil {
		h.t.Fatal(err)
	}
	h.wait()
	body, _ := json.Marshal(m)
	if err := h.k.EnvManifest(ctx, name, body); err != nil {
		h.t.Fatal(err)
	}
	h.wait()
	now := time.Now().UTC()
	rec, _ := json.Marshal(proto.SaveRecord{
		Seq: 1, Kind: proto.SaveBase, StartedAt: now.Add(-time.Minute), FinishedAt: now, Files: 1904, Bytes: 1 << 20,
		Parts: []proto.Part{{Name: "base-00000001/part-001.tar.zst", BoxFileID: "", Bytes: 1 << 20}},
	})
	if err := h.k.SaveRecorded(ctx, name, rec); err != nil {
		h.t.Fatal(err)
	}
	h.wait()
	return h.sprite(name)
}

func watchRequest(name string) view.WatchRequest {
	return view.WatchRequest{Name: name, SaveIntervalS: 30, AutoStepIn: true, Rehearse: "daily_if_used"}
}

func containsAll(have []string, want ...string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

func (f *fakeSprites) setFrozen(name string, frozen bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sprites[name].Frozen = frozen
}

func (f *fakeSprites) setRestore(fn func(sprite string, args []string) restoreResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restore = fn
}

func (f *fakeSprites) setFailDelete(fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failDelete = fail
}
