//go:build unix

package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config"
)

// Android hands the engine a file descriptor instead of a path, so a picked
// video is never copied into the app's cache. This test proves the descriptor
// path uploads, hashes and de-duplicates exactly like the path flow.
func TestUploadFromFileDescriptor(t *testing.T) {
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
	rpc := func(method string, body any) map[string]any {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, "http://"+srv.Addr+"/rpc/"+method, bytes.NewReader(b))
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
	if out := rpc("melyqon/vault/create", map[string]any{"password": "a long master password"}); out["ok"] != true {
		t.Fatalf("create: %v", out)
	}

	data := bytes.Repeat([]byte("android-content-uri-"), 30000)
	srcPath := filepath.Join(tmp, "clip.mp4")
	if err := os.WriteFile(srcPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// newFD plays the role of ParcelFileDescriptor.detachFd(): a fresh
	// descriptor the engine owns and closes.
	newFD := func() int {
		f, err := os.Open(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		fd, err := syscall.Dup(int(f.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		return fd
	}
	check := func(dst string) map[string]any {
		out := rpc("melyqon/upload/check", map[string]any{"files": []any{map[string]any{"fd": newFD(), "name": "clip.mp4", "dst": dst}}})
		return out["results"].([]any)[0].(map[string]any)
	}

	if r := check("Videos/clip.mp4"); r["status"] != "new" || r["size"].(float64) != float64(len(data)) {
		t.Fatalf("fd check: %v", r)
	}
	out := rpc("melyqon/upload/start", map[string]any{"fd": newFD(), "name": "clip.mp4", "dst": "Videos/clip.mp4"})
	if out["ok"] != true {
		t.Fatalf("start: %v", out)
	}
	id := out["id"].(string)
	var hash string
	for i := 0; i < 200 && hash == ""; i++ {
		for _, j := range rpc("melyqon/upload/status", map[string]any{})["jobs"].([]any) {
			m := j.(map[string]any)
			if m["id"] == id && m["state"] == "failed" {
				t.Fatalf("failed: %v", m["error"])
			}
			if m["id"] == id && m["state"] == "done" {
				hash = m["hash"].(string)
				if m["done"].(float64) != float64(len(data)) {
					t.Fatalf("finished job must report full size, got %v", m["done"])
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if hash == "" {
		t.Fatal("upload did not finish")
	}
	// same bytes under another name, again via a descriptor, is a duplicate
	if r := check("Elsewhere/renamed.mp4"); r["status"] != "duplicate" || r["existing"] != "Videos/clip.mp4" {
		t.Fatalf("fd duplicate not detected: %v", r)
	}
	// a bogus descriptor is rejected, not trusted
	if out := rpc("melyqon/upload/start", map[string]any{"fd": 1, "name": "x", "dst": "x"}); out["ok"] == true {
		t.Fatal("stdout accepted as a source")
	}
	if log := rpc("melyqon/diag/log", map[string]any{}); log["ok"] != true || len(log["log"].(string)) == 0 {
		t.Fatal("diagnostics log is empty")
	}
}
