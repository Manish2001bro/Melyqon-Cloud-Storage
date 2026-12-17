package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/fs/rc"
	"github.com/rclone/rclone/melyqon/vault"
)

// Category codes returned to the UI.
const (
	catOther = 0
	catPhoto = 1
	catVideo = 2
	catDoc   = 3
	catAudio = 4
)

var extCat = map[string]int{}

func init() {
	set := func(c int, exts ...string) {
		for _, e := range exts {
			extCat["."+e] = c
		}
	}
	set(catPhoto, "jpg", "jpeg", "png", "gif", "webp", "heic", "heif", "bmp", "tif", "tiff", "dng", "avif")
	set(catVideo, "mp4", "mkv", "mov", "webm", "m4v", "avi", "3gp", "mpg", "mpeg", "wmv", "flv", "ts")
	set(catAudio, "mp3", "m4a", "flac", "wav", "ogg", "aac", "opus", "wma", "amr")
	set(catDoc, "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "md", "csv", "rtf", "odt", "ods", "odp", "epub", "json", "xml", "html", "zip_")
}

func categoryOf(name string) int { return extCat[strings.ToLower(path.Ext(name))] }

// system paths are hidden from the library
func isSystem(p string) bool { return p == ".melyqon" || strings.HasPrefix(p, ".melyqon/") }

type libItem struct {
	P  string `json:"p"`
	S  int64  `json:"s"`
	T  int64  `json:"t"`
	C  int    `json:"c"`
	Th string `json:"th,omitempty"` // thumbnail id, when one exists
}

var (
	libMu    sync.Mutex
	libCache []libItem
	libAt    time.Time
)

func invalidateLibrary() {
	libMu.Lock()
	libAt = time.Time{}
	libMu.Unlock()
}

const libraryLabel = "library"

func libraryFile() string { return filepath.Join(e.dataDir, "library.mqc") }

// saveLibrary stores the listing sealed with the vault key, so the next start
// can show the whole drive instantly (it is refreshed in the background).
func saveLibrary(items []libItem) {
	e.mu.Lock()
	dek := append([]byte(nil), e.dek...)
	e.mu.Unlock()
	if len(dek) == 0 {
		return
	}
	b, err := json.Marshal(items)
	if err != nil {
		return
	}
	tmp := libraryFile() + ".tmp"
	if os.WriteFile(tmp, vault.Seal(dek, libraryLabel, b), 0o600) == nil {
		_ = os.Rename(tmp, libraryFile())
	}
}

func loadLibrary() []libItem {
	e.mu.Lock()
	dek := append([]byte(nil), e.dek...)
	e.mu.Unlock()
	if len(dek) == 0 {
		return nil
	}
	blob, err := os.ReadFile(libraryFile())
	if err != nil {
		return nil
	}
	plain, err := vault.Open(dek, libraryLabel, blob)
	if err != nil {
		return nil
	}
	var items []libItem
	if json.Unmarshal(plain, &items) != nil {
		return nil
	}
	return items
}

// melyqon/library/list: every file in the vault, flat, decrypted on-device.
// Categories and search then need no server and no extra data.
func rcLibraryList(ctx context.Context, in rc.Params) (rc.Params, error) {
	force, _ := in.GetBool("force")
	libMu.Lock()
	fresh := !libAt.IsZero() && time.Since(libAt) < 2*time.Minute && !force
	if fresh {
		items := withThumbs(libCache)
		libMu.Unlock()
		return ok2("items", items), nil
	}
	// Cold start: answer at once from the sealed snapshot and say it is stale,
	// so the app shows the drive immediately and then asks for a fresh listing.
	if !force && libCache == nil {
		if snap := loadLibrary(); snap != nil {
			libCache = snap
			libMu.Unlock()
			out := ok2("items", withThumbs(snap))
			out["stale"] = true
			return out, nil
		}
	}
	libMu.Unlock()

	vf, err := VaultFs(ctx)
	if err != nil {
		return fail("locked", err.Error()), nil
	}
	var items []libItem
	opt := operations.ListJSONOpt{Recurse: true, FilesOnly: true, NoMimeType: true}
	err = operations.ListJSON(ctx, vf, "", &opt, func(it *operations.ListJSONItem) error {
		if it.IsDir || isSystem(it.Path) {
			return nil
		}
		items = append(items, libItem{P: it.Path, S: it.Size, T: it.ModTime.When.Unix(), C: categoryOf(it.Name)})
		return nil
	})
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	sort.Slice(items, func(a, b int) bool { return items[a].T > items[b].T })
	libMu.Lock()
	libCache, libAt = items, time.Now()
	out := withThumbs(libCache)
	libMu.Unlock()
	go saveLibrary(items)
	return ok2("items", out), nil
}

func isNotFound(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "directory not found") || strings.Contains(err.Error(), "not found"))
}

func withThumbs(src []libItem) []libItem {
	out := make([]libItem, len(src))
	copy(out, src)
	if c := getCatalog(); c != nil {
		idx := c.pathIndex()
		for i := range out {
			if e, ok := idx[out[i].P]; ok && e.Th {
				out[i].Th = e.H[:32]
			}
		}
	}
	return out
}

// ---- catalog upkeep after rename / delete ------------------------------------

func rcCatalogMove(ctx context.Context, in rc.Params) (rc.Params, error) {
	from, err := in.GetString("from")
	if err != nil {
		return nil, err
	}
	to, err := in.GetString("to")
	if err != nil {
		return nil, err
	}
	if c := getCatalog(); c != nil {
		c.move(cleanVaultPath(from), cleanVaultPath(to))
		schedulePush()
	}
	invalidateLibrary()
	return ok(), nil
}

func rcCatalogForget(ctx context.Context, in rc.Params) (rc.Params, error) {
	p, err := in.GetString("path")
	if err != nil {
		return nil, err
	}
	if c := getCatalog(); c != nil {
		gone := c.forget(cleanVaultPath(p))
		if vf, err := VaultFs(ctx); err == nil {
			for _, h := range gone {
				id := h[:32]
				if o, err := vf.NewObject(ctx, thumbPath(id)); err == nil {
					_ = o.Remove(ctx)
				}
				_ = os.Remove(thumbCachePath(id))
			}
		}
		schedulePush()
	}
	invalidateLibrary()
	return ok(), nil
}

// ---- thumbnails -----------------------------------------------------------------
//
// A thumbnail is a ~10-20 KB JPEG made on the device that owns the original.
// It is stored in the vault like any other file (so rclone crypt encrypts its
// name and contents with the user's key) and cached, bounded, on this device.

const thumbCacheBudget = 80 << 20

var thumbSem = make(chan struct{}, 4)

func thumbPath(id string) string { return thumbDir + "/" + id + ".jpg" }

func thumbCachePath(id string) string {
	return filepath.Join(e.dataDir, "thumbs", id+".jpg")
}

func validThumbID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func rcThumbPut(ctx context.Context, in rc.Params) (rc.Params, error) {
	id, err := in.GetString("id")
	if err != nil {
		return nil, err
	}
	b64, err := in.GetString("data")
	if err != nil {
		return nil, err
	}
	if !validThumbID(id) {
		return fail("bad_id", "invalid thumbnail id"), nil
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(data) == 0 || len(data) > 512<<10 {
		return fail("bad_data", "thumbnail must be 1 byte - 512 KB"), nil
	}
	vf, err := VaultFs(ctx)
	if err != nil {
		return fail("locked", err.Error()), nil
	}
	if err := vf.Mkdir(ctx, thumbDir); err != nil {
		return nil, err
	}
	if _, err := operations.Rcat(ctx, vf, thumbPath(id), io.NopCloser(bytes.NewReader(data)), time.Now(), nil); err != nil {
		return nil, err
	}
	writeThumbCache(id, data)
	if c := getCatalog(); c != nil {
		c.setThumb(id) // entries are keyed by full hash; match by prefix below
		c.markThumbByPrefix(id)
		schedulePush()
	}
	return ok(), nil
}

func (c *catalog) markThumbByPrefix(id string) {
	c.mu.Lock()
	for h, en := range c.byHash {
		if strings.HasPrefix(h, id) && !en.Th {
			en.Th = true
			c.dirty = true
		}
	}
	c.mu.Unlock()
	c.scheduleSave()
}

func writeThumbCache(id string, data []byte) {
	p := thumbCachePath(id)
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	if os.WriteFile(p, data, 0o600) != nil {
		return
	}
	// Only walk the directory when the running total says we may be over budget.
	if thumbApprox.Add(int64(len(data))) > thumbCacheBudget {
		trimThumbCache()
	}
}

var thumbApprox atomic.Int64

var trimMu sync.Mutex

// trimThumbCache keeps the on-device cache under thumbCacheBudget (LRU by mtime).
func trimThumbCache() {
	if !trimMu.TryLock() {
		return
	}
	defer trimMu.Unlock()
	dir := filepath.Join(e.dataDir, "thumbs")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type fi struct {
		p string
		s int64
		t time.Time
	}
	var all []fi
	var total int64
	for _, en := range ents {
		info, err := en.Info()
		if err != nil || en.IsDir() {
			continue
		}
		all = append(all, fi{filepath.Join(dir, en.Name()), info.Size(), info.ModTime()})
		total += info.Size()
	}
	thumbApprox.Store(total)
	if total <= thumbCacheBudget {
		return
	}
	sort.Slice(all, func(a, b int) bool { return all[a].t.Before(all[b].t) })
	for _, f := range all {
		if total <= thumbCacheBudget*8/10 {
			break
		}
		if os.Remove(f.p) == nil {
			total -= f.s
		}
	}
	thumbApprox.Store(total)
}

func clearThumbCache() {
	_ = os.RemoveAll(filepath.Join(e.dataDir, "thumbs"))
	thumbApprox.Store(0)
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.URL.Query().Get("id")
	if !validThumbID(id) {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	cp := thumbCachePath(id)
	if f, err := os.Open(cp); err == nil {
		defer func() { _ = f.Close() }()
		if st, err := f.Stat(); err == nil {
			w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
			if time.Since(st.ModTime()) > time.Hour { // LRU touch, but not on every scroll
				now := time.Now()
				_ = os.Chtimes(cp, now, now)
			}
		}
		_, _ = io.Copy(w, f)
		return
	}
	select {
	case thumbSem <- struct{}{}:
		defer func() { <-thumbSem }()
	case <-r.Context().Done():
		return
	}
	vf, err := VaultFs(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	o, err := vf.NewObject(r.Context(), thumbPath(id))
	if err != nil {
		http.Error(w, "no thumbnail", http.StatusNotFound)
		return
	}
	rd, err := o.Open(r.Context())
	if err != nil {
		http.Error(w, "open failed", http.StatusBadGateway)
		return
	}
	defer func() { _ = rd.Close() }()
	b, err := io.ReadAll(io.LimitReader(rd, 1<<20))
	if err != nil {
		http.Error(w, "read failed", http.StatusBadGateway)
		return
	}
	writeThumbCache(id, b)
	_, _ = w.Write(b)
}

var _ = fs.ErrorObjectNotFound

// thumbCacheBytes reports the on-device preview cache size.
func thumbCacheBytes() int64 {
	var total int64
	ents, err := os.ReadDir(filepath.Join(e.dataDir, "thumbs"))
	if err != nil {
		return 0
	}
	for _, en := range ents {
		if info, err := en.Info(); err == nil && !en.IsDir() {
			total += info.Size()
		}
	}
	return total
}

func rcCacheInfo(ctx context.Context, in rc.Params) (rc.Params, error) {
	return ok("thumbBytes", thumbCacheBytes()), nil
}

func rcCacheClear(ctx context.Context, in rc.Params) (rc.Params, error) {
	clearThumbCache()
	return ok(), nil
}
