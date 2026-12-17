package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"github.com/rclone/rclone/fs"
	"io"
	mrand "math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config"

	_ "github.com/rclone/rclone/backend/crypt"
	_ "github.com/rclone/rclone/backend/local"
)

// End-to-end test of vault + encryption + streaming + API guard, using the
// local backend in place of TeraBox (everything above the backend is real).
func TestVaultEncryptStreamEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	config.FileSetValue(rawRemote, "type", "local")
	e.mu.Lock()
	e.cookie, e.session = "test", SessionOK
	e.mu.Unlock()
	registerRC()

	srv, err := Serve("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	base := "http://" + srv.Addr

	rpc := func(method string, body any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, base+"/rpc/"+method, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+srv.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// --- create vault
	if _, out := rpc("melyqon/vault/create", map[string]any{"password": "short"}); out["code"] != "weak_password" {
		t.Fatalf("weak password not rejected: %v", out)
	}
	st, out := rpc("melyqon/vault/create", map[string]any{"password": "a long master password"})
	if st != 200 || out["ok"] != true {
		t.Fatalf("create: %d %v", st, out)
	}
	recovery := out["recoveryKey"].(string)
	if _, err := os.Stat(filepath.Join(tmp, "Melyqon-System", "vault.json")); err != nil {
		t.Fatalf("vault file not written: %v", err)
	}

	// --- upload plaintext through the API; stored data must be ciphertext
	secret := []byte(strings.Repeat("TOP-SECRET-PAYLOAD-", 5000))
	req, _ := http.NewRequest(http.MethodPut, base+"/upload?p=docs/hello.txt&t="+srv.Token, bytes.NewReader(secret))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("upload: %v %v", err, resp)
	}
	_ = resp.Body.Close()
	_ = filepath.Walk(filepath.Join(tmp, "Melyqon"), func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if strings.Contains(strings.ToLower(info.Name()), "hello") || strings.Contains(strings.ToLower(info.Name()), "docs") {
			t.Errorf("plaintext name leaked: %s", p)
		}
		if !info.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte("TOP-SECRET")) {
				t.Errorf("plaintext content leaked in %s", p)
			}
		}
		return nil
	})

	// --- ranged streaming of decrypted content
	req, _ = http.NewRequest(http.MethodGet, base+"/stream?p=docs/hello.txt&t="+srv.Token, nil)
	req.Header.Set("Range", "bytes=19-37")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(got) != "TOP-SECRET-PAYLOAD-" {
		t.Fatalf("range read wrong: %d %q", resp.StatusCode, got)
	}

	// --- lock / unlock matrix
	rpc("melyqon/vault/lock", map[string]any{})
	if _, err := VaultFs(context.Background()); err == nil {
		t.Fatal("vault usable while locked")
	}
	if _, out := rpc("melyqon/vault/unlock", map[string]any{"password": "wrong wrong wrong"}); out["code"] != "bad_password" {
		t.Fatalf("wrong password accepted: %v", out)
	}
	if _, out := rpc("melyqon/vault/unlock", map[string]any{"password": "a long master password"}); out["ok"] != true {
		t.Fatalf("password unlock failed: %v", out)
	}
	dek := ""
	rpc("melyqon/vault/lock", map[string]any{})
	if _, out := rpc("melyqon/vault/unlock", map[string]any{"recoveryKey": recovery}); out["ok"] != true {
		t.Fatalf("recovery unlock failed: %v", out)
	} else {
		dek = out["dek"].(string)
	}
	rpc("melyqon/vault/lock", map[string]any{})
	if _, out := rpc("melyqon/vault/unlock", map[string]any{"dek": dek}); out["ok"] != true {
		t.Fatalf("device-key unlock failed: %v", out)
	}
	// stream still works after re-unlock
	resp, _ = http.Get(base + "/stream?p=docs/hello.txt&t=" + srv.Token)
	got, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, secret) {
		t.Fatal("full read mismatch after re-unlock")
	}

	// --- password change keeps data readable
	if _, out := rpc("melyqon/vault/changePassword", map[string]any{"newPassword": "another long password!"}); out["ok"] != true {
		t.Fatalf("change password: %v", out)
	}
	rpc("melyqon/vault/lock", map[string]any{})
	if _, out := rpc("melyqon/vault/unlock", map[string]any{"password": "a long master password"}); out["ok"] == true {
		t.Fatal("old password still works")
	}
	if _, out := rpc("melyqon/vault/unlock", map[string]any{"password": "another long password!"}); out["ok"] != true {
		t.Fatalf("new password failed: %v", out)
	}

	// --- API guard
	if st, _ := rpc("config/dump", map[string]any{}); st != http.StatusForbidden {
		t.Fatalf("config/dump reachable: %d", st)
	}
	if st, _ := rpc("operations/list", map[string]any{"fs": "mtb:", "remote": ""}); st != http.StatusForbidden {
		t.Fatalf("raw remote reachable: %d", st)
	}
	if st, _ := rpc("operations/list", map[string]any{"fs": ":local,x=y:", "remote": ""}); st != http.StatusForbidden {
		t.Fatalf("connection string reachable: %d", st)
	}
	r2, _ := http.NewRequest(http.MethodPost, base+"/rpc/melyqon/state", nil)
	if resp, _ := http.DefaultClient.Do(r2); resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("unauthenticated RPC accepted")
	}
	r3, _ := http.NewRequest(http.MethodGet, base+"/health", nil)
	r3.Host = "evil.example.com:80"
	if resp, _ := http.DefaultClient.Do(r3); resp.StatusCode != http.StatusForbidden {
		t.Fatal("DNS-rebinding host accepted")
	}
}

func TestUploadDedupLibraryThumbs(t *testing.T) {
	tmp := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()
	e.mu.Lock()
	e.dataDir = filepath.Join(tmp, "data")
	e.cookie, e.session = "test", SessionOK
	e.mu.Unlock()
	if err := os.MkdirAll(e.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	config.FileSetValue(rawRemote, "type", "local")
	registerRC()
	srv, err := Serve("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	base := "http://" + srv.Addr
	rpc := func(method string, body any) map[string]any {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, base+"/rpc/"+method, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+srv.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	get := func(u string) (int, []byte) {
		resp, err := http.Get(base + u + "&t=" + srv.Token)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	if out := rpc("melyqon/vault/create", map[string]any{"password": "a long master password"}); out["ok"] != true {
		t.Fatalf("create: %v", out)
	}

	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(src, 0o755)
	content := bytes.Repeat([]byte("melyqon-dedup-"), 20000) // 280 KB
	other := bytes.Repeat([]byte("different-data"), 20000)   // same size, other content
	for name, data := range map[string][]byte{"a.bin": content, "b.bin": content, "c.bin": other, "pic.jpg": []byte("not-really-a-jpeg")} {
		if err := os.WriteFile(filepath.Join(src, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, dst string) map[string]any {
		out := rpc("melyqon/upload/check", map[string]any{"files": []any{map[string]any{"src": filepath.Join(src, name), "dst": dst}}})
		return out["results"].([]any)[0].(map[string]any)
	}
	upload := func(name, dst string) string {
		out := rpc("melyqon/upload/start", map[string]any{"src": filepath.Join(src, name), "dst": dst})
		if out["ok"] != true {
			t.Fatalf("start: %v", out)
		}
		id := out["id"].(string)
		for i := 0; i < 200; i++ {
			st := rpc("melyqon/upload/status", map[string]any{})
			for _, j := range st["jobs"].([]any) {
				m := j.(map[string]any)
				if m["id"] == id && m["state"] == "done" {
					return m["hash"].(string)
				}
				if m["id"] == id && m["state"] == "failed" {
					t.Fatalf("upload failed: %v", m["error"])
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("upload timed out")
		return ""
	}

	if r := check("a.bin", "Docs/a.bin"); r["status"] != "new" {
		t.Fatalf("fresh file should be new: %v", r)
	}
	hash := upload("a.bin", "Docs/a.bin")
	if len(hash) != 64 {
		t.Fatalf("bad hash %q", hash)
	}
	if r := check("a.bin", "Docs/a.bin"); r["status"] != "exists" {
		t.Fatalf("same path+size should be exists: %v", r)
	}
	if r := check("b.bin", "Other/renamed.bin"); r["status"] != "duplicate" || r["existing"] != "Docs/a.bin" {
		t.Fatalf("renamed copy should be duplicate of Docs/a.bin: %v", r)
	}
	if r := check("c.bin", "Other/c.bin"); r["status"] != "new" {
		t.Fatalf("same size, different content must be new: %v", r)
	}
	upload("pic.jpg", "Photos/pic.jpg")

	// library: flat, categorised, system folder hidden
	lib := rpc("melyqon/library/list", map[string]any{"force": true})
	cats := map[string]float64{}
	for _, it := range lib["items"].([]any) {
		m := it.(map[string]any)
		cats[m["p"].(string)] = m["c"].(float64)
		if strings.HasPrefix(m["p"].(string), ".melyqon") || strings.HasPrefix(m["p"].(string), "Melyqon-System") {
			t.Fatalf("system file leaked into library: %v", m["p"])
		}
	}
	if cats["Photos/pic.jpg"] != catPhoto || cats["Docs/a.bin"] != catOther || len(cats) != 2 {
		t.Fatalf("library wrong: %v", cats)
	}

	// thumbnail: stored encrypted, served back, survives cache loss
	id := hash[:32]
	jpeg := []byte("\xff\xd8\xff\xe0tiny-jpeg-bytes")
	if out := rpc("melyqon/thumb/put", map[string]any{"id": id, "data": base64.StdEncoding.EncodeToString(jpeg)}); out["ok"] != true {
		t.Fatalf("thumb put: %v", out)
	}
	if code, b := get("/thumb?id=" + id); code != 200 || !bytes.Equal(b, jpeg) {
		t.Fatalf("thumb get: %d %q", code, b)
	}
	if info := rpc("melyqon/cache/info", map[string]any{}); info["thumbBytes"].(float64) != float64(len(jpeg)) {
		t.Fatalf("cache info wrong: %v", info)
	}
	_ = os.Remove(thumbCachePath(id)) // force a decrypting fetch from the vault
	if code, b := get("/thumb?id=" + id); code != 200 || !bytes.Equal(b, jpeg) {
		t.Fatalf("thumb refetch: %d %q", code, b)
	}
	_ = filepath.Walk(filepath.Join(tmp, "Melyqon"), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("tiny-jpeg-bytes")) {
				t.Errorf("plaintext thumbnail leaked in %s", p)
			}
		}
		return nil
	})
	lib = rpc("melyqon/library/list", map[string]any{"force": true})
	found := false
	for _, it := range lib["items"].([]any) {
		if m := it.(map[string]any); m["p"] == "Docs/a.bin" && m["th"] == id {
			found = true
		}
	}
	if !found {
		t.Fatal("library does not report the thumbnail id")
	}

	rpc("melyqon/cache/clear", map[string]any{})
	if info := rpc("melyqon/cache/info", map[string]any{}); info["thumbBytes"].(float64) != 0 {
		t.Fatalf("cache not cleared: %v", info)
	}

	// the sealed library snapshot answers instantly on a cold start
	time.Sleep(300 * time.Millisecond) // saveLibrary runs in the background
	rpc("melyqon/vault/lock", map[string]any{})
	if out := rpc("melyqon/vault/unlock", map[string]any{"password": "a long master password"}); out["ok"] != true {
		t.Fatalf("unlock: %v", out)
	}
	snap := rpc("melyqon/library/list", map[string]any{})
	if snap["stale"] != true || len(snap["items"].([]any)) != 2 {
		t.Fatalf("cold-start snapshot wrong: stale=%v items=%v", snap["stale"], snap["items"])
	}
	if fresh := rpc("melyqon/library/list", map[string]any{"force": true}); fresh["stale"] == true || len(fresh["items"].([]any)) != 2 {
		t.Fatalf("forced listing should be fresh: %v", fresh["stale"])
	}

	// catalog survives lock/unlock (sealed on disk)
	rpc("melyqon/vault/lock", map[string]any{})
	if out := rpc("melyqon/vault/unlock", map[string]any{"password": "a long master password"}); out["ok"] != true {
		t.Fatalf("unlock: %v", out)
	}
	if r := check("b.bin", "Other/renamed.bin"); r["status"] != "duplicate" {
		t.Fatalf("catalog lost across lock/unlock: %v", r)
	}
	if _, err := os.Stat(thumbCachePath(id)); err == nil {
		t.Fatal("decrypted thumbnail cache must be wiped on lock")
	}

	// deleting forgets the file and its thumbnail
	rpc("melyqon/catalog/forget", map[string]any{"path": "Docs/a.bin"})
	if code, _ := get("/thumb?id=" + id); code != http.StatusNotFound {
		t.Fatalf("thumbnail should be gone after forget: %d", code)
	}
}

func TestPrefetchStreamRangesAndSeeks(t *testing.T) {
	// shrink the tunables so a few MB exercise ramp-up, parallelism and seeks
	oldF, oldM, oldS, oldD := prefetchFirst, prefetchMax, prefetchStreams, dlChunk
	prefetchFirst, prefetchMax, prefetchStreams, dlChunk = 16<<10, 128<<10, 6, 96<<10
	defer func() { prefetchFirst, prefetchMax, prefetchStreams, dlChunk = oldF, oldM, oldS, oldD }()

	tmp := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()
	e.mu.Lock()
	e.dataDir = filepath.Join(tmp, "data")
	e.cookie, e.session = "test", SessionOK
	e.mu.Unlock()
	_ = os.MkdirAll(e.dataDir, 0o700)
	config.FileSetValue(rawRemote, "type", "local")
	registerRC()
	srv, err := Serve("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	base := "http://" + srv.Addr

	b, _ := json.Marshal(map[string]any{"password": "a long master password"})
	req, _ := http.NewRequest(http.MethodPost, base+"/rpc/melyqon/vault/create", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+srv.Token)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("create: %v", err)
	}

	data := make([]byte, 3<<20+12345)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	put, _ := http.NewRequest(http.MethodPut, base+"/upload?p=big/video.mp4&t="+srv.Token, bytes.NewReader(data))
	if resp, err := http.DefaultClient.Do(put); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("upload: %v %v", err, resp)
	}

	// full download, attachment header, exact bytes
	resp, err := http.Get(base + "/stream?p=big/video.mp4&dl=1&t=" + srv.Token)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, data) {
		t.Fatalf("full download mismatch: status %d len %d want %d", resp.StatusCode, len(got), len(data))
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "video.mp4") {
		t.Fatalf("missing attachment header: %q", resp.Header.Get("Content-Disposition"))
	}

	// many random ranges, as a video player seeking around would send
	rng := mrand.New(mrand.NewSource(7))
	for i := 0; i < 40; i++ {
		start := rng.Int63n(int64(len(data)))
		end := start + rng.Int63n(600<<10)
		if end >= int64(len(data)) {
			end = int64(len(data)) - 1
		}
		r, _ := http.NewRequest(http.MethodGet, base+"/stream?p=big/video.mp4&t="+srv.Token, nil)
		r.Header.Set("Range", "bytes="+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10))
		rs, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		part, _ := io.ReadAll(rs.Body)
		_ = rs.Body.Close()
		if rs.StatusCode != http.StatusPartialContent || !bytes.Equal(part, data[start:end+1]) {
			t.Fatalf("range %d-%d wrong: status %d, %d bytes", start, end, rs.StatusCode, len(part))
		}
	}

	// reader-level seek pattern: forward, back, to the end, then start again
	vf, err := VaultFs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	obj, err := vf.NewObject(context.Background(), "big/video.mp4")
	if err != nil {
		t.Fatal(err)
	}
	pr := newPrefetchReader(context.Background(), obj, nil, streamProfile())
	defer func() { _ = pr.Close() }()
	read := func(at int64, n int) []byte {
		if _, err := pr.Seek(at, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(pr, buf); err != nil {
			t.Fatalf("read at %d: %v", at, err)
		}
		return buf
	}
	for _, c := range []struct {
		at int64
		n  int
	}{{0, 70000}, {1 << 20, 400000}, {5000, 10}, {int64(len(data)) - 1000, 1000}, {123, 2 << 20}} {
		if !bytes.Equal(read(c.at, c.n), data[c.at:c.at+int64(c.n)]) {
			t.Fatalf("seek read mismatch at %d", c.at)
		}
	}
	if end, _ := pr.Seek(0, io.SeekEnd); end != int64(len(data)) {
		t.Fatalf("size via SeekEnd wrong: %d", end)
	}
}

// slowObj behaves like a cloud host that throttles every connection.
type slowObj struct {
	fs.Object
	perConn int // bytes per second per connection
}

type slowReader struct {
	io.ReadCloser
	perConn int
}

func (s slowReader) Read(p []byte) (int, error) {
	if len(p) > 64<<10 {
		p = p[:64<<10]
	}
	n, err := s.ReadCloser.Read(p)
	time.Sleep(time.Duration(float64(n) / float64(s.perConn) * float64(time.Second)))
	return n, err
}

func (o slowObj) Open(ctx context.Context, opts ...fs.OpenOption) (io.ReadCloser, error) {
	time.Sleep(30 * time.Millisecond) // per-request latency
	rc, err := o.Object.Open(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return slowReader{rc, o.perConn}, nil
}

// Measures what the parallel reader buys on a throttled host and records the
// numbers in the test log (go test -v).
func TestPrefetchBeatsSingleConnectionWhenThrottled(t *testing.T) {
	tmp := t.TempDir()
	data := make([]byte, 8<<20)
	_, _ = rand.Read(data)
	if err := os.WriteFile(filepath.Join(tmp, "f.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	lf, err := fs.NewFs(context.Background(), tmp)
	if err != nil {
		t.Fatal(err)
	}
	base, err := lf.NewObject(context.Background(), "f.bin")
	if err != nil {
		t.Fatal(err)
	}
	obj := slowObj{Object: base, perConn: 3 << 20} // 3 MB/s per connection

	t0 := time.Now()
	rc, _ := obj.Open(context.Background())
	single, _ := io.ReadAll(rc)
	_ = rc.Close()
	dSingle := time.Since(t0)

	t0 = time.Now()
	pr := newPrefetchReader(context.Background(), obj, nil, downloadProfile())
	par, err := io.ReadAll(pr)
	_ = pr.Close()
	dPar := time.Since(t0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(single, data) || !bytes.Equal(par, data) {
		t.Fatal("content mismatch")
	}
	mb := float64(len(data)) / (1 << 20)
	t.Logf("8 MB at 3 MB/s per connection: single %.1fs (%.1f MB/s) vs parallel %.1fs (%.1f MB/s) = %.1fx",
		dSingle.Seconds(), mb/dSingle.Seconds(), dPar.Seconds(), mb/dPar.Seconds(), dSingle.Seconds()/dPar.Seconds())
	if dPar*25 > dSingle*10 { // require at least 2.5x
		t.Fatalf("parallel reader should be at least 2.5x faster: %v vs %v", dPar, dSingle)
	}
}
