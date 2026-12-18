package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/fs/rc"
	"golang.org/x/sync/semaphore"
)

// Upload job states.
const (
	jobQueued   = "queued"
	jobRunning  = "running"
	jobDone     = "done"
	jobFailed   = "failed"
	jobCanceled = "canceled"
)

type uploadJob struct {
	ID     string `json:"id"`
	Src    string `json:"src"`
	Dst    string `json:"dst"`
	Size   int64  `json:"size"`
	done   atomic.Int64
	State  string `json:"state"`
	Err    string `json:"error,omitempty"`
	Hash   string `json:"hash,omitempty"`
	Ended  int64  `json:"-"`
	cancel context.CancelFunc

	started   time.Time
	finalAt   atomic.Int64 // unix nanos when the last byte was read, 0 before
	lastShown atomic.Int64 // progress never moves backwards
}

var (
	jobsMu sync.Mutex
	jobs   = map[string]*uploadJob{}
	// Weighted scheduling: a big file (which already uploads 5+ chunks in
	// parallel) takes half the capacity, a small file one sixth. So 2 large
	// uploads or 6 small ones run at once: small files are latency-bound and
	// gain most from running side by side.
	upSem = semaphore.NewWeighted(6)
)

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func cleanVaultPath(p string) string {
	p = path.Clean("/" + filepath.ToSlash(p))
	if p == "/" {
		return ""
	}
	return p[1:]
}

func hashLocal(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return hashFile(ctx, f)
}

// hashFile hashes f from its current position to the end.
func hashFile(ctx context.Context, f *os.File) (string, error) {
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// openSource opens the file to upload. On Android the picked file arrives as a
// detached file descriptor (fd) of a content:// URI, so the app never copies
// it into its own storage; elsewhere it is a plain absolute path.
func openSource(m map[string]any) (f *os.File, name string, err error) {
	name, _ = m["name"].(string)
	if fdv, ok := m["fd"].(float64); ok {
		fd := int(fdv)
		if fd <= 2 {
			return nil, "", errors.New("bad file descriptor")
		}
		f = os.NewFile(uintptr(fd), "melyqon-source")
		if f == nil {
			return nil, "", errors.New("bad file descriptor")
		}
		st, serr := f.Stat()
		if serr != nil || !st.Mode().IsRegular() {
			_ = f.Close()
			return nil, "", errors.New("source is not a regular file")
		}
		if name == "" {
			name = "file"
		}
		return f, name, nil
	}
	src, _ := m["src"].(string)
	if src == "" || !filepath.IsAbs(src) {
		return nil, "", errors.New("src must be an absolute path")
	}
	f, err = os.Open(src)
	if err != nil {
		return nil, "", err
	}
	if st, serr := f.Stat(); serr != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, "", errors.New("source is not a regular file")
	}
	if name == "" {
		name = filepath.Base(src)
	}
	return f, name, nil
}

// ---- melyqon/upload/check --------------------------------------------------
//
// Cheap-first duplicate detection, so nobody burns mobile data on a file that
// is already in the vault:
//  1. same destination path with the same size  -> "exists" (instant)
//  2. any catalogued file with the same size    -> hash the local file and
//     compare with SHA-256 (renamed copies are caught too)  -> "duplicate"
//  3. otherwise                                 -> "new" (no hashing needed)
func rcUploadCheck(ctx context.Context, in rc.Params) (rc.Params, error) {
	raw, ok := in["files"].([]any)
	if !ok {
		return nil, rc.ErrParamNotFound("files")
	}
	vf, err := VaultFs(ctx)
	if err != nil {
		return fail("locked", err.Error()), nil
	}
	c := getCatalog()
	// One directory listing per folder instead of one API call per file: a
	// 50-photo batch costs 1-2 requests here instead of 50.
	dirSizes := map[string]map[string]int64{}
	listDir := func(dir string) map[string]int64 {
		if m, ok := dirSizes[dir]; ok {
			return m
		}
		m := map[string]int64{}
		if entries, err := vf.List(ctx, dir); err == nil {
			for _, en := range entries {
				if o, ok := en.(fs.Object); ok {
					m[path.Base(o.Remote())] = o.Size()
				}
			}
		}
		dirSizes[dir] = m
		return m
	}
	results := make([]map[string]any, 0, len(raw))
	for idx, item := range raw {
		m, _ := item.(map[string]any)
		res := func() map[string]any {
			dst, _ := m["dst"].(string)
			dst = cleanVaultPath(dst)
			res := map[string]any{"i": idx, "dst": dst, "status": "new"}
			f, name, err := openSource(m)
			if err != nil {
				res["status"] = "error"
				res["message"] = err.Error()
				return res
			}
			defer func() { _ = f.Close() }()
			res["name"] = name
			st, err := f.Stat()
			if err != nil {
				res["status"] = "error"
				res["message"] = err.Error()
				return res
			}
			res["size"] = st.Size()
			dir := path.Dir(dst)
			if dir == "." {
				dir = ""
			}
			if sz, found := listDir(dir)[path.Base(dst)]; found && sz == st.Size() {
				res["status"] = "exists"
				res["existing"] = dst
				return res
			}
			if c != nil && len(c.candidates(st.Size())) > 0 {
				h, err := hashFile(ctx, f)
				if err != nil {
					res["status"] = "error"
					res["message"] = err.Error()
					return res
				}
				res["hash"] = h
				if en, ok := c.byHashGet(h); ok {
					if _, err := vf.NewObject(ctx, en.P); err == nil {
						res["status"] = "duplicate"
						res["existing"] = en.P
					} else if errors.Is(err, fs.ErrorObjectNotFound) || errors.Is(err, fs.ErrorDirNotFound) {
						c.drop(h) // it was deleted elsewhere
					}
				}
			}
			return res
		}()
		results = append(results, res)
	}
	return ok2("results", results), nil
}

func ok2(k string, v any) rc.Params { return rc.Params{"ok": true, k: v} }

// ---- melyqon/upload/start --------------------------------------------------
//
// One pass over the local file: bytes stream into the encrypted vault while a
// SHA-256 is computed on the side (no second read, no extra battery).
func rcUploadStart(ctx context.Context, in rc.Params) (rc.Params, error) {
	dstRaw, err := in.GetString("dst")
	if err != nil {
		return nil, err
	}
	dst := cleanVaultPath(dstRaw)
	if dst == "" {
		return fail("bad_path", "dst must be non-empty"), nil
	}
	if _, err := VaultFs(ctx); err != nil {
		if fdv, ok := in["fd"].(float64); ok && fdv > 2 {
			_ = os.NewFile(uintptr(fdv), "melyqon-source").Close() // do not leak the descriptor
		}
		return fail("locked", err.Error()), nil
	}
	f, name, err := openSource(in)
	if err != nil {
		return fail("bad_path", err.Error()), nil
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fail("bad_path", err.Error()), nil
	}
	jctx, cancel := context.WithCancel(context.Background())
	j := &uploadJob{ID: newID(), Src: name, Dst: dst, Size: st.Size(), State: jobQueued, cancel: cancel, started: time.Now()}
	jobsMu.Lock()
	jobs[j.ID] = j
	jobsMu.Unlock()
	diagf("upload %s queued: %s (%d bytes)", j.ID, dst, j.Size)
	go runUpload(jctx, j, f, st.ModTime())
	return ok("id", j.ID), nil
}

func runUpload(ctx context.Context, j *uploadJob, f *os.File, mod time.Time) {
	defer func() { _ = f.Close() }()
	weight := int64(1)
	if j.Size > 8<<20 {
		weight = 3
	}
	if err := upSem.Acquire(ctx, weight); err != nil {
		finishJob(j, jobCanceled, err)
		return
	}
	defer upSem.Release(weight)
	setState(j, jobRunning)
	diagf("upload %s started", j.ID)

	// Watchdog: all bytes sent but the server never confirms -> give up and
	// say so, instead of showing "100%" forever.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if at := j.finalAt.Load(); at != 0 && time.Since(time.Unix(0, at)) > 10*time.Minute {
					diagf("upload %s: server did not confirm for 10 minutes; giving up", j.ID)
					j.cancel()
					return
				}
			}
		}
	}()

	err := func() error {
		vf, err := VaultFs(ctx)
		if err != nil {
			return err
		}
		if dir := path.Dir(j.Dst); dir != "." {
			if err := vf.Mkdir(ctx, dir); err != nil {
				return err
			}
		}
		h := sha256.New()
		r := io.TeeReader(&sizeWatchReader{r: f, j: j}, h)
		if _, err := operations.RcatSize(ctx, vf, j.Dst, io.NopCloser(r), j.Size, mod, nil); err != nil {
			return err
		}
		sum := hex.EncodeToString(h.Sum(nil))
		jobsMu.Lock()
		j.Hash = sum
		jobsMu.Unlock()
		if c := getCatalog(); c != nil {
			c.add(centry{H: sum, S: j.Size, P: j.Dst})
			schedulePush()
		}
		return nil
	}()
	switch {
	case err == nil:
		finishJob(j, jobDone, nil)
		invalidateLibrary()
	case errors.Is(err, context.Canceled):
		finishJob(j, jobCanceled, err)
	default:
		finishJob(j, jobFailed, err)
	}
}

// sizeWatchReader counts bytes read and notes when the last one was read.
type sizeWatchReader struct {
	r io.Reader
	j *uploadJob
}

func (s *sizeWatchReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		if s.j.done.Add(int64(n)) >= s.j.Size && s.j.finalAt.CompareAndSwap(0, time.Now().UnixNano()) {
			diagf("upload %s: all %d bytes read after %s, waiting for the server to finish", s.j.ID, s.j.Size, time.Since(s.j.started).Round(time.Second))
		}
	}
	return n, err
}

func setState(j *uploadJob, s string) {
	jobsMu.Lock()
	j.State = s
	jobsMu.Unlock()
}

func finishJob(j *uploadJob, s string, err error) {
	jobsMu.Lock()
	if j.Ended != 0 { // already finished (for example cancelled by the user)
		jobsMu.Unlock()
		return
	}
	j.State = s
	if err != nil && s == jobFailed {
		j.Err = err.Error()
	}
	j.Ended = time.Now().Unix()
	jobsMu.Unlock()
	if err != nil {
		diagf("upload %s %s after %s: %v", j.ID, s, time.Since(j.started).Round(time.Second), err)
	} else {
		diagf("upload %s %s in %s", j.ID, s, time.Since(j.started).Round(time.Second))
	}
}

func rcUploadStatus(ctx context.Context, in rc.Params) (rc.Params, error) {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	now := time.Now().Unix()
	out := make([]map[string]any, 0, len(jobs))
	ids := make([]string, 0, len(jobs))
	for id, j := range jobs {
		if j.Ended != 0 && now-j.Ended > 600 { // forget finished jobs after 10 min
			delete(jobs, id)
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		j := jobs[id]
		// "read" counts bytes handed to the uploader; up to a few chunks of that
		// are still in flight, so "done" (what the UI shows as progress) holds
		// those back and never claims 100% before the server has the data.
		read := j.done.Load()
		inflight := int64(e.uploadThreads+1) * (4 << 20)
		shown := read - inflight
		if shown < 0 {
			shown = 0
		}
		if j.Ended != 0 && j.State == jobDone {
			shown = j.Size
		}
		if prev := j.lastShown.Load(); shown < prev {
			shown = prev
		}
		j.lastShown.Store(shown)
		m := map[string]any{"id": j.ID, "dst": j.Dst, "src": j.Src, "size": j.Size,
			"done": shown, "read": read, "state": j.State}
		if j.Err != "" {
			m["error"] = j.Err
		}
		if j.Hash != "" {
			m["hash"] = j.Hash
		}
		out = append(out, m)
	}
	return ok2("jobs", out), nil
}

func rcUploadCancel(ctx context.Context, in rc.Params) (rc.Params, error) {
	id, err := in.GetString("id")
	if err != nil {
		return nil, err
	}
	jobsMu.Lock()
	j := jobs[id]
	jobsMu.Unlock()
	if j != nil && j.cancel != nil {
		j.cancel()
		finishJob(j, jobCanceled, context.Canceled) // do not wait for a stuck server call
	}
	return ok(), nil
}
