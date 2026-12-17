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
	for _, item := range raw {
		m, _ := item.(map[string]any)
		src, _ := m["src"].(string)
		dst, _ := m["dst"].(string)
		dst = cleanVaultPath(dst)
		res := map[string]any{"src": src, "dst": dst, "status": "new"}
		st, err := os.Stat(src)
		if err != nil || !st.Mode().IsRegular() {
			res["status"] = "error"
			res["message"] = "cannot read file"
			results = append(results, res)
			continue
		}
		res["size"] = st.Size()
		dir := path.Dir(dst)
		if dir == "." {
			dir = ""
		}
		if sz, found := listDir(dir)[path.Base(dst)]; found && sz == st.Size() {
			res["status"] = "exists"
			res["existing"] = dst
			results = append(results, res)
			continue
		}
		if c != nil {
			if cands := c.candidates(st.Size()); len(cands) > 0 {
				h, err := hashLocal(ctx, src)
				if err != nil {
					return nil, err
				}
				res["hash"] = h
				if e, ok := c.byHashGet(h); ok {
					if _, err := vf.NewObject(ctx, e.P); err == nil {
						res["status"] = "duplicate"
						res["existing"] = e.P
					} else if errors.Is(err, fs.ErrorObjectNotFound) || errors.Is(err, fs.ErrorDirNotFound) {
						c.drop(h) // it was deleted elsewhere
					}
				}
			}
		}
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
	src, err := in.GetString("src")
	if err != nil {
		return nil, err
	}
	dstRaw, err := in.GetString("dst")
	if err != nil {
		return nil, err
	}
	dst := cleanVaultPath(dstRaw)
	if dst == "" || !filepath.IsAbs(src) {
		return fail("bad_path", "src must be absolute and dst non-empty"), nil
	}
	st, err := os.Stat(src)
	if err != nil || !st.Mode().IsRegular() {
		return fail("bad_path", "cannot read source file"), nil
	}
	if _, err := VaultFs(ctx); err != nil {
		return fail("locked", err.Error()), nil
	}
	jctx, cancel := context.WithCancel(context.Background())
	j := &uploadJob{ID: newID(), Src: src, Dst: dst, Size: st.Size(), State: jobQueued, cancel: cancel}
	jobsMu.Lock()
	jobs[j.ID] = j
	jobsMu.Unlock()
	go runUpload(jctx, j, st.ModTime())
	return ok("id", j.ID), nil
}

func runUpload(ctx context.Context, j *uploadJob, mod time.Time) {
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

	err := func() error {
		vf, err := VaultFs(ctx)
		if err != nil {
			return err
		}
		f, err := os.Open(j.Src)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if dir := path.Dir(j.Dst); dir != "." {
			if err := vf.Mkdir(ctx, dir); err != nil {
				return err
			}
		}
		h := sha256.New()
		r := io.TeeReader(countingReader{r: f, n: &j.done}, h)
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

func setState(j *uploadJob, s string) {
	jobsMu.Lock()
	j.State = s
	jobsMu.Unlock()
}

func finishJob(j *uploadJob, s string, err error) {
	jobsMu.Lock()
	j.State = s
	if err != nil && s == jobFailed {
		j.Err = err.Error()
	}
	j.Ended = time.Now().Unix()
	jobsMu.Unlock()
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
		m := map[string]any{"id": j.ID, "dst": j.Dst, "src": j.Src, "size": j.Size,
			"done": j.done.Load(), "state": j.State}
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
	}
	return ok(), nil
}
