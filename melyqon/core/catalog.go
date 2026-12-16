package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/melyqon/vault"
)

// The catalog remembers, for every file Melyqon uploaded, its content hash,
// size, path and whether an encrypted thumbnail exists. It powers
//
//   - "already uploaded" detection (exact, by SHA-256, even if renamed),
//   - thumbnail lookup for the photo/video grid.
//
// It is sealed with a key derived from the vault key, so it can live on disk
// and in the user's own cloud account (to follow them across devices) without
// revealing anything.
const (
	catalogLabel  = "catalog"
	catalogRemote = "Melyqon-System/catalog.mqc"
	thumbDir      = ".melyqon/t"
)

type centry struct {
	H  string `json:"h"`            // sha256 hex of the plaintext
	S  int64  `json:"s"`            // size
	P  string `json:"p"`            // path inside the vault
	Th bool   `json:"th,omitempty"` // an encrypted thumbnail exists
	T  int64  `json:"t"`            // unix seconds when recorded
}

type catalog struct {
	mu     sync.Mutex
	byHash map[string]*centry
	bySize map[int64]map[string]struct{}
	dirty  bool
	file   string
	dek    []byte
	timer  *time.Timer
}

func newCatalog(file string, dek []byte) *catalog {
	c := &catalog{byHash: map[string]*centry{}, bySize: map[int64]map[string]struct{}{}, file: file, dek: append([]byte(nil), dek...)}
	if b, err := os.ReadFile(file); err == nil {
		_ = c.mergeSealed(b)
	}
	return c
}

func (c *catalog) put(e centry) {
	if old, ok := c.byHash[e.H]; ok && old.S != e.S {
		delete(c.bySize[old.S], e.H)
	}
	cp := e
	c.byHash[e.H] = &cp
	if c.bySize[e.S] == nil {
		c.bySize[e.S] = map[string]struct{}{}
	}
	c.bySize[e.S][e.H] = struct{}{}
}

func (c *catalog) add(e centry) {
	c.mu.Lock()
	if e.T == 0 {
		e.T = time.Now().Unix()
	}
	if old, ok := c.byHash[e.H]; ok && old.Th {
		e.Th = true
	}
	c.put(e)
	c.dirty = true
	c.mu.Unlock()
	c.scheduleSave()
}

func (c *catalog) setThumb(hash string) bool {
	c.mu.Lock()
	e, ok := c.byHash[hash]
	if ok {
		e.Th = true
		c.dirty = true
	}
	c.mu.Unlock()
	if ok {
		c.scheduleSave()
	}
	return ok
}

// candidates returns entries with exactly this size.
func (c *catalog) candidates(size int64) []centry {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []centry
	for h := range c.bySize[size] {
		out = append(out, *c.byHash[h])
	}
	return out
}

func (c *catalog) byHashGet(h string) (centry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byHash[h]
	if !ok {
		return centry{}, false
	}
	return *e, true
}

func (c *catalog) drop(h string) {
	c.mu.Lock()
	if e, ok := c.byHash[h]; ok {
		delete(c.bySize[e.S], h)
		delete(c.byHash, h)
		c.dirty = true
	}
	c.mu.Unlock()
	c.scheduleSave()
}

// pathIndex maps vault path -> entry (copy), for the library listing.
func (c *catalog) pathIndex() map[string]centry {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := make(map[string]centry, len(c.byHash))
	for _, e := range c.byHash {
		m[e.P] = *e
	}
	return m
}

// forget removes entries at p (a file) or below p (a folder). It returns the
// hashes whose thumbnails should be deleted.
func (c *catalog) forget(p string) []string {
	c.mu.Lock()
	var gone []string
	for h, e := range c.byHash {
		if e.P == p || strings.HasPrefix(e.P, p+"/") {
			if e.Th {
				gone = append(gone, h)
			}
			delete(c.bySize[e.S], h)
			delete(c.byHash, h)
			c.dirty = true
		}
	}
	c.mu.Unlock()
	c.scheduleSave()
	return gone
}

// move renames entries at from (file) or below from (folder).
func (c *catalog) move(from, to string) {
	c.mu.Lock()
	for _, e := range c.byHash {
		switch {
		case e.P == from:
			e.P = to
			c.dirty = true
		case strings.HasPrefix(e.P, from+"/"):
			e.P = to + e.P[len(from):]
			c.dirty = true
		}
	}
	c.mu.Unlock()
	c.scheduleSave()
}

func (c *catalog) marshalSealed() ([]byte, error) {
	c.mu.Lock()
	list := make([]centry, 0, len(c.byHash))
	for _, e := range c.byHash {
		list = append(list, *e)
	}
	c.mu.Unlock()
	b, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	return vault.Seal(c.dek, catalogLabel, b), nil
}

// mergeSealed unions a sealed catalog into this one. It reports whether
// anything new was learned.
func (c *catalog) mergeSealed(blob []byte) error {
	plain, err := vault.Open(c.dek, catalogLabel, blob)
	if err != nil {
		return err
	}
	var list []centry
	if err := json.Unmarshal(plain, &list); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range list {
		cur, ok := c.byHash[e.H]
		switch {
		case !ok:
			c.put(e)
			c.dirty = true
		case e.T > cur.T || (e.Th && !cur.Th):
			th := cur.Th || e.Th
			c.put(e)
			c.byHash[e.H].Th = th
			c.dirty = true
		}
	}
	return nil
}

func (c *catalog) scheduleSave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		return
	}
	c.timer = time.AfterFunc(2*time.Second, func() {
		c.mu.Lock()
		c.timer = nil
		c.mu.Unlock()
		_ = c.saveLocal()
	})
}

func (c *catalog) saveLocal() error {
	c.mu.Lock()
	dirty := c.dirty
	c.dirty = false
	c.mu.Unlock()
	if !dirty {
		return nil
	}
	b, err := c.marshalSealed()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.file), 0o700); err != nil {
		return err
	}
	tmp := c.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.file)
}

// ---- engine wiring ---------------------------------------------------------

var (
	catMu sync.Mutex
	cat   *catalog
)

func getCatalog() *catalog {
	catMu.Lock()
	defer catMu.Unlock()
	return cat
}

func openCatalog(dek []byte) {
	c := newCatalog(filepath.Join(e.dataDir, "catalog.mqc"), dek)
	catMu.Lock()
	cat = c
	catMu.Unlock()
	go syncCatalogRemote(c)
}

func closeCatalog() {
	catMu.Lock()
	c := cat
	cat = nil
	catMu.Unlock()
	if c != nil {
		_ = c.saveLocal()
		for i := range c.dek {
			c.dek[i] = 0
		}
	}
}

// syncCatalogRemote pulls the account's catalog, merges, and pushes back if
// this device knew something the account did not.
func syncCatalogRemote(c *catalog) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f, err := rawFs(ctx)
	if err != nil {
		return
	}
	if o, err := f.NewObject(ctx, catalogRemote); err == nil {
		if r, err := o.Open(ctx); err == nil {
			b, _ := io.ReadAll(io.LimitReader(r, 64<<20))
			_ = r.Close()
			_ = c.mergeSealed(b)
		}
	} else if !errors.Is(err, fs.ErrorObjectNotFound) && !errors.Is(err, fs.ErrorDirNotFound) {
		return
	}
	pushCatalog(ctx, c, f)
}

func pushCatalog(ctx context.Context, c *catalog, f fs.Fs) {
	b, err := c.marshalSealed()
	if err != nil {
		return
	}
	_ = c.saveLocal()
	if err := writeRawFile(ctx, f, catalogRemote, b); err != nil {
		fs.Debugf(nil, "melyqon: catalog push failed: %v", err)
	}
}

var pushTimer *time.Timer
var pushMu sync.Mutex

// schedulePush batches many uploads into a single catalog write.
func schedulePush() {
	pushMu.Lock()
	defer pushMu.Unlock()
	if pushTimer != nil {
		return
	}
	pushTimer = time.AfterFunc(20*time.Second, func() {
		pushMu.Lock()
		pushTimer = nil
		pushMu.Unlock()
		c := getCatalog()
		if c == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if f, err := rawFs(ctx); err == nil {
			pushCatalog(ctx, c, f)
		}
	})
}

// writeRawFile atomically replaces name on f (upload tmp, delete, move).
func writeRawFile(ctx context.Context, f fs.Fs, name string, data []byte) error {
	if dir := filepath.ToSlash(filepath.Dir(name)); dir != "." {
		if err := f.Mkdir(ctx, dir); err != nil {
			return err
		}
	}
	tmp := name + ".new"
	if old, err := f.NewObject(ctx, tmp); err == nil {
		_ = old.Remove(ctx)
	}
	if _, err := operations.Rcat(ctx, f, tmp, io.NopCloser(bytesReader(data)), time.Now(), nil); err != nil {
		return err
	}
	if cur, err := f.NewObject(ctx, name); err == nil {
		if err := cur.Remove(ctx); err != nil {
			return err
		}
	}
	return operations.MoveFile(ctx, f, f, name, tmp)
}
