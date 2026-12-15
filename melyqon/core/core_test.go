package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
