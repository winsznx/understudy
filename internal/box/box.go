// Package box is the typed client for the Box API v2.0 through the Box
// connector. The connector's base URL maps to https://api.box.com/2.0;
// uploads go to the upload host, whose gateway path is unverified (V-2), so
// that path is configurable on the Client.
package box

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// Connector limits (PRD 17.2).
const (
	MaxUpload   = 50 << 20
	MaxDownload = 64 << 20
)

// RootFolderID is Box's "All Files" folder.
const RootFolderID = "0"

// DefaultRoot is Understudy's top folder name in the owner's Box.
const DefaultRoot = "Understudy"

// DefaultAPIPrefix is the API host's path under the connector (V-2).
const DefaultAPIPrefix = "/2.0"

// DefaultUploadPrefix is upload.box.com/api/2.0 under the Box connector,
// as its usage_snippet shows: "$BOX_GATEWAY/upload/files/content" (V-2).
const DefaultUploadPrefix = "/upload"

// uploadTimeout is set explicitly on upload calls because UploadRole may be
// a role the gateway has no default timeout for.
const uploadTimeout = 120 * time.Second

const listPageSize = 1000

// Client makes Box calls.
type Client struct {
	gw *gateway.Client
	// Root is the top folder's name, normally "Understudy".
	Root string
	// UploadRole is the connection used for the upload host. It defaults to
	// the Box connection; set it to a separately registered role if the
	// upload host turns out to need its own connector.
	UploadRole gateway.Role
	// UploadPrefix is prepended to upload-host paths such as /files/content.
	UploadPrefix string
	// APIPrefix is prepended to API-host paths such as /folders/0/items.
	APIPrefix string

	mu      sync.Mutex
	folders map[string]string
}

// New returns a client with the default root and upload path.
func New(gw *gateway.Client) *Client {
	return &Client{
		gw:           gw,
		Root:         DefaultRoot,
		UploadRole:   gateway.RoleBox,
		UploadPrefix: DefaultUploadPrefix,
		APIPrefix:    DefaultAPIPrefix,
		folders:      map[string]string{"/": RootFolderID},
	}
}

// ItemType is "file" or "folder".
type ItemType string

const (
	TypeFile   ItemType = "file"
	TypeFolder ItemType = "folder"
)

// Item is a Box file or folder (mini or full form).
type Item struct {
	Type           ItemType        `json:"type"`
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Size           int64           `json:"size"`
	SHA1           string          `json:"sha1,omitempty"`
	ETag           string          `json:"etag,omitempty"`
	ModifiedAt     *time.Time      `json:"modified_at,omitempty"`
	PathCollection *pathCollection `json:"path_collection,omitempty"`
}

type pathCollection struct {
	Entries []Item `json:"entries"`
}

// User is the connected Box account.
type User struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Login         string `json:"login"`
	SpaceAmount   int64  `json:"space_amount"`
	SpaceUsed     int64  `json:"space_used"`
	MaxUploadSize int64  `json:"max_upload_size"`
}

// CurrentUser reads GET /users/me, the Setup screen's test call.
func (c *Client) CurrentUser(ctx context.Context) (*User, error) {
	var u User
	if err := c.getJSON(ctx, gateway.Request{Path: "/users/me"}, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// ErrNotFound means a path doesn't exist in Box.
var ErrNotFound = errors.New("not found in Box")

// SpriteFolder returns "<sprite>__<id8>", where id8 is the first 8 hex
// characters of the Sprite ID after its "sprite-" prefix. The ID part keeps
// folders apart when a name is reused for a new Sprite.
func SpriteFolder(spriteName, spriteID string) (string, error) {
	rest := strings.TrimPrefix(spriteID, "sprite-")
	var hexChars []byte
	for i := 0; i < len(rest) && len(hexChars) < 8; i++ {
		ch := rest[i]
		switch {
		case ch >= '0' && ch <= '9', ch >= 'a' && ch <= 'f':
			hexChars = append(hexChars, ch)
		case ch >= 'A' && ch <= 'F':
			hexChars = append(hexChars, ch+('a'-'A'))
		case ch == '-':
		default:
			return "", fmt.Errorf("sprite id %q has a non-hex character", spriteID)
		}
	}
	if spriteName == "" || len(hexChars) < 8 {
		return "", fmt.Errorf("can't name a Box folder for sprite %q with id %q", spriteName, spriteID)
	}
	return spriteName + "__" + string(hexChars), nil
}

func splitPath(p string) ([]string, error) {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return nil, fmt.Errorf("box path %q must be absolute and clean", p)
	}
	if p == "/" {
		return nil, nil
	}
	return strings.Split(p[1:], "/"), nil
}

func (c *Client) cached(p string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, ok := c.folders[p]
	return id, ok
}

func (c *Client) remember(p, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.folders[p] = id
}

func (c *Client) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.folders = map[string]string{"/": RootFolderID}
}

// EnsureFolderPath creates every missing folder along p (such as
// "/Understudy/mason__a04a04b4/saves") and returns the last folder's ID.
// IDs are cached; if the owner deleted a cached folder, the walk restarts
// once from the root.
func (c *Client) EnsureFolderPath(ctx context.Context, p string) (string, error) {
	id, err := c.ensure(ctx, p)
	if gateway.StatusOf(err) == http.StatusNotFound {
		c.forget()
		id, err = c.ensure(ctx, p)
	}
	return id, err
}

func (c *Client) ensure(ctx context.Context, p string) (string, error) {
	parts, err := splitPath(p)
	if err != nil {
		return "", err
	}
	parent, cur := RootFolderID, ""
	for _, name := range parts {
		cur += "/" + name
		if id, ok := c.cached(cur); ok {
			parent = id
			continue
		}
		id, err := c.createFolder(ctx, parent, name)
		if err != nil {
			return "", err
		}
		c.remember(cur, id)
		parent = id
	}
	return parent, nil
}

func (c *Client) createFolder(ctx context.Context, parentID, name string) (string, error) {
	body, err := json.Marshal(map[string]any{"name": name, "parent": map[string]string{"id": parentID}})
	if err != nil {
		return "", err
	}
	resp, err := c.api(ctx, gateway.Request{
		Method: http.MethodPost,
		Path:   "/folders",
		Query:  url.Values{"fields": {"id,type,name"}},
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   body,
	})
	if gateway.StatusOf(err) == http.StatusConflict {
		if id := conflictID(err, TypeFolder, ""); id != "" {
			return id, nil
		}
		return "", err
	}
	if err != nil {
		return "", err
	}
	var it Item
	if err := json.Unmarshal(resp.Body, &it); err != nil || it.ID == "" {
		return "", decodeErr("POST /folders", resp.Body, err)
	}
	return it.ID, nil
}

// conflictID reads the existing item's ID from a 409 body. Box sends
// context_info.conflicts as an array for folder creates and as a single
// object for uploads. When sha1 is set, the conflicting file must have that
// hash, which proves an earlier attempt of the same upload landed.
func conflictID(err error, want ItemType, sha1 string) string {
	var ge *gateway.Error
	if !errors.As(err, &ge) {
		return ""
	}
	var body struct {
		ContextInfo struct {
			Conflicts json.RawMessage `json:"conflicts"`
		} `json:"context_info"`
	}
	if json.Unmarshal([]byte(ge.Body), &body) != nil || len(body.ContextInfo.Conflicts) == 0 {
		return ""
	}
	var items []Item
	if json.Unmarshal(body.ContextInfo.Conflicts, &items) != nil {
		var one Item
		if json.Unmarshal(body.ContextInfo.Conflicts, &one) != nil {
			return ""
		}
		items = []Item{one}
	}
	for _, it := range items {
		if it.Type != want || it.ID == "" {
			continue
		}
		if sha1 != "" && !strings.EqualFold(it.SHA1, sha1) {
			continue
		}
		return it.ID
	}
	return ""
}

// ListFolder returns every item in a folder, following offset pagination.
func (c *Client) ListFolder(ctx context.Context, folderID string) ([]Item, error) {
	var out []Item
	for offset := 0; ; {
		q := url.Values{
			"fields": {"id,type,name,size,sha1,etag,modified_at"},
			"limit":  {strconv.Itoa(listPageSize)},
			"offset": {strconv.Itoa(offset)},
		}
		var page struct {
			TotalCount int    `json:"total_count"`
			Entries    []Item `json:"entries"`
		}
		if err := c.getJSON(ctx, gateway.Request{Path: "/folders/" + url.PathEscape(folderID) + "/items", Query: q}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Entries...)
		offset += len(page.Entries)
		if len(page.Entries) == 0 || offset >= page.TotalCount {
			return out, nil
		}
	}
}

// FindPath resolves an absolute path to an item, or returns ErrNotFound.
func (c *Client) FindPath(ctx context.Context, p string) (*Item, error) {
	parts, err := splitPath(p)
	if err != nil {
		return nil, err
	}
	cur := &Item{Type: TypeFolder, ID: RootFolderID, Name: "All Files"}
	for i, name := range parts {
		if cur.Type != TypeFolder {
			return nil, fmt.Errorf("%s: %w", p, ErrNotFound)
		}
		items, err := c.ListFolder(ctx, cur.ID)
		if err != nil {
			return nil, err
		}
		var next *Item
		for j := range items {
			if items[j].Name == name {
				next = &items[j]
				break
			}
		}
		if next == nil {
			return nil, fmt.Errorf("%s: %w", p, ErrNotFound)
		}
		if next.Type == TypeFolder {
			c.remember("/"+strings.Join(parts[:i+1], "/"), next.ID)
		}
		cur = next
	}
	return cur, nil
}

// Upload creates a new file with POST /files/content on the upload host.
// Gateway retries are safe: Box answers a repeated upload with 409, and if
// the existing file has the same SHA-1 the earlier attempt landed and its
// ID is returned.
func (c *Client) Upload(ctx context.Context, folderID, name string, data []byte) (*Item, error) {
	attrs := map[string]any{"name": name, "parent": map[string]string{"id": folderID}}
	sum := sha1Hex(data)
	it, err := c.upload(ctx, "/files/content", attrs, name, data, sum)
	if gateway.StatusOf(err) == http.StatusConflict {
		if id := conflictID(err, TypeFile, sum); id != "" {
			return &Item{Type: TypeFile, ID: id, Name: name, Size: int64(len(data)), SHA1: sum}, nil
		}
	}
	return it, err
}

// UploadVersion uploads new content for an existing file (index.json,
// STATE.md) with POST /files/{id}/content on the upload host.
func (c *Client) UploadVersion(ctx context.Context, fileID, name string, data []byte) (*Item, error) {
	attrs := map[string]any{}
	if name != "" {
		attrs["name"] = name
	}
	return c.upload(ctx, "/files/"+url.PathEscape(fileID)+"/content", attrs, name, data, sha1Hex(data))
}

// Put uploads name into folderID, or a new version if a file of that name
// already exists there.
func (c *Client) Put(ctx context.Context, folderID, name string, data []byte) (*Item, error) {
	it, err := c.Upload(ctx, folderID, name, data)
	if gateway.StatusOf(err) != http.StatusConflict {
		return it, err
	}
	id := conflictID(err, TypeFile, "")
	if id == "" {
		return nil, err
	}
	return c.UploadVersion(ctx, id, name, data)
}

func (c *Client) upload(ctx context.Context, p string, attrs map[string]any, name string, data []byte, sum string) (*Item, error) {
	if len(data) > MaxUpload {
		return nil, fmt.Errorf("uploading %s: %d bytes is over the Box connector's 50 MiB upload cap", name, len(data))
	}
	attrJSON, err := json.Marshal(attrs)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	// Box requires the attributes part before the file part.
	if err := mw.WriteField("attributes", string(attrJSON)); err != nil {
		return nil, err
	}
	fname := name
	if fname == "" {
		fname = "file"
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, fname))
	h.Set("Content-Type", "application/octet-stream")
	fw, err := mw.CreatePart(h)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	role := c.UploadRole
	if role == "" {
		role = gateway.RoleBox
	}
	resp, err := c.gw.Do(ctx, role, gateway.Request{
		Method: http.MethodPost,
		Path:   strings.TrimRight(c.UploadPrefix, "/") + p,
		Header: http.Header{
			"Content-Type": {mw.FormDataContentType()},
			// Box checks the upload against this SHA-1 (despite the name).
			"Content-Md5": {sum},
		},
		Body:    buf.Bytes(),
		Timeout: uploadTimeout,
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []Item `json:"entries"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil || len(out.Entries) == 0 || out.Entries[0].ID == "" {
		return nil, decodeErr("POST "+p, resp.Body, err)
	}
	return &out.Entries[0], nil
}

func sha1Hex(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

// Download streams a file's content. The reader fails once more than
// MaxDownload bytes arrive, matching the connector's per-response cap so a
// truncated part is never mistaken for a whole one. The caller closes it.
func (c *Client) Download(ctx context.Context, fileID string) (io.ReadCloser, error) {
	resp, err := c.api(ctx, gateway.Request{
		Path:   "/files/" + url.PathEscape(fileID) + "/content",
		Stream: true,
	})
	if err != nil {
		return nil, err
	}
	if resp.Raw.ContentLength > MaxDownload {
		resp.Raw.Body.Close()
		return nil, fmt.Errorf("downloading Box file %s: %d bytes is over the 64 MiB per-response cap", fileID, resp.Raw.ContentLength)
	}
	return &cappedReader{rc: resp.Raw.Body, left: MaxDownload, id: fileID}, nil
}

type cappedReader struct {
	rc   io.ReadCloser
	left int64
	id   string
}

func (r *cappedReader) Read(p []byte) (int, error) {
	if r.left < 0 {
		return 0, r.overErr()
	}
	if int64(len(p)) > r.left+1 {
		p = p[:r.left+1]
	}
	n, err := r.rc.Read(p)
	r.left -= int64(n)
	if r.left < 0 {
		return 0, r.overErr()
	}
	return n, err
}

func (r *cappedReader) overErr() error {
	return fmt.Errorf("downloading Box file %s: response passed the 64 MiB per-response cap", r.id)
}

func (r *cappedReader) Close() error { return r.rc.Close() }

// RefusedDeleteError is returned, before any network call, for a delete
// outside the paths retention may touch.
type RefusedDeleteError struct {
	Path   string
	Reason string
}

func (e *RefusedDeleteError) Error() string {
	return fmt.Sprintf("refusing to delete Box item at %q: %s", e.Path, e.Reason)
}

var spriteFolderRe = regexp.MustCompile(`^.+__[0-9a-f]{8}$`)

// CheckDeletable reports whether retention may delete the item at p: only
// something strictly inside /<root>/<sprite>__<id8>/saves/ or
// /<root>/_keeper/.
func (c *Client) CheckDeletable(p string) error {
	parts, err := splitPath(p)
	if err != nil {
		return &RefusedDeleteError{Path: p, Reason: err.Error()}
	}
	root := c.Root
	if root == "" {
		root = DefaultRoot
	}
	switch {
	case len(parts) >= 3 && parts[0] == root && parts[1] == "_keeper":
		return nil
	case len(parts) >= 4 && parts[0] == root && spriteFolderRe.MatchString(parts[1]) && parts[2] == "saves":
		return nil
	}
	return &RefusedDeleteError{Path: p, Reason: fmt.Sprintf("only items inside /%s/<sprite>__<id8>/saves/ or /%s/_keeper/ may be deleted", root, root)}
}

// Delete removes a file or folder for retention. The caller states the
// item's path; it must pass CheckDeletable, and Box must report the same
// path for that ID, so a wrong ID can't delete something else.
func (c *Client) Delete(ctx context.Context, typ ItemType, id, p string) error {
	if err := c.CheckDeletable(p); err != nil {
		return err
	}
	if typ != TypeFile && typ != TypeFolder {
		return &RefusedDeleteError{Path: p, Reason: fmt.Sprintf("unknown item type %q", typ)}
	}
	base := "/files/"
	if typ == TypeFolder {
		base = "/folders/"
	}
	var it Item
	if err := c.getJSON(ctx, gateway.Request{Path: base + url.PathEscape(id), Query: url.Values{"fields": {"id,type,name,path_collection"}}}, &it); err != nil {
		return err
	}
	if got := resolvedPath(it); got != p {
		return &RefusedDeleteError{Path: p, Reason: fmt.Sprintf("Box says item %s is at %q", id, got)}
	}
	req := gateway.Request{Method: http.MethodDelete, Path: base + url.PathEscape(id)}
	if typ == TypeFolder {
		req.Query = url.Values{"recursive": {"true"}}
	}
	_, err := c.api(ctx, req)
	return err
}

func resolvedPath(it Item) string {
	var parts []string
	if it.PathCollection != nil {
		for _, e := range it.PathCollection.Entries {
			if e.ID == RootFolderID {
				continue
			}
			parts = append(parts, e.Name)
		}
	}
	parts = append(parts, it.Name)
	return "/" + strings.Join(parts, "/")
}

// Usage returns the bytes stored under the root folder, from Box's folder
// size, or 0 if the root doesn't exist yet.
func (c *Client) Usage(ctx context.Context) (int64, error) {
	root := c.Root
	if root == "" {
		root = DefaultRoot
	}
	it, err := c.FindPath(ctx, "/"+root)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var f Item
	if err := c.getJSON(ctx, gateway.Request{Path: "/folders/" + url.PathEscape(it.ID), Query: url.Values{"fields": {"id,size"}}}, &f); err != nil {
		return 0, err
	}
	return f.Size, nil
}

// api sends a request to the Box API host. The connector's base URL is
// Box's root, so API paths need the /2.0 prefix (its usage_snippet, read
// live 2026-11-30: "$BOX_GATEWAY/2.0/folders/0/items").
func (c *Client) api(ctx context.Context, req gateway.Request) (*gateway.Response, error) {
	req.Path = strings.TrimRight(c.APIPrefix, "/") + req.Path
	resp, err := c.gw.Do(ctx, gateway.RoleBox, req)
	return resp, unsupported(err)
}

// ErrUnsupported means the Box connector refuses this kind of call. Read
// live on 2026-11-30: it forwards listing, downloads, uploads, new versions
// and folder creation, but answers 403 "endpoint is not supported by the
// Box connector" to DELETE, PUT (rename or move) and trash.
var ErrUnsupported = errors.New("the Box connector doesn't support this call")

func unsupported(err error) error {
	var ge *gateway.Error
	if errors.As(err, &ge) && ge.Status == http.StatusForbidden && strings.Contains(ge.Body, "not supported") {
		return fmt.Errorf("%w: %s %s", ErrUnsupported, ge.Method, ge.Path)
	}
	return err
}

func (c *Client) getJSON(ctx context.Context, req gateway.Request, v any) error {
	resp, err := c.api(ctx, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp.Body, v); err != nil {
		return decodeErr("GET "+req.Path, resp.Body, err)
	}
	return nil
}

// DecodeError means a 2xx body didn't have the documented shape.
type DecodeError struct {
	Op   string
	Body string
	Err  error
}

func (e *DecodeError) Error() string {
	body := e.Body
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("box %s: unexpected response (%v): %s", e.Op, e.Err, body)
}

func (e *DecodeError) Unwrap() error { return e.Err }

func decodeErr(op string, body []byte, err error) error {
	if err == nil {
		err = errors.New("missing id")
	}
	return &DecodeError{Op: op, Body: string(body), Err: err}
}
