package core

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/librclone/librclone"
)

// allowed lists the rclone RC methods the UI may call. Everything else (in
// particular config/*, which could reveal the session cookie, and
// core/command) is refused even with a valid token.
var allowedPrefixes = []string{"melyqon/"}
var allowedExact = map[string]bool{
	"operations/list": true, "operations/stat": true, "operations/about": true,
	"operations/mkdir": true, "operations/rmdir": true, "operations/purge": true,
	"operations/deletefile": true, "operations/copyfile": true, "operations/movefile": true,
	"sync/move": true, "sync/copy": true,
	"core/stats": true, "core/transferred": true, "core/stats-reset": true,
	"job/status": true, "job/list": true, "job/stop": true, "job/stopgroup": true,
}

// fsAllowed makes sure RC calls only touch the encrypted vault or plain local
// paths. The raw TeraBox remote (which would bypass encryption) and rclone
// connection strings (":backend,opt=...:") are refused.
func fsAllowed(in map[string]any) bool {
	for _, k := range []string{"fs", "srcFs", "dstFs"} {
		v, ok := in[k].(string)
		if !ok {
			continue
		}
		if strings.HasPrefix(v, vaultRemote+":") || isLocalPath(v) {
			continue
		}
		return false
	}
	return true
}

func isLocalPath(v string) bool {
	if strings.HasPrefix(v, "/") || strings.HasPrefix(v, `\\`) {
		return true
	}
	if len(v) >= 3 && v[1] == ':' && (v[2] == '/' || v[2] == '\\') {
		c := v[0] | 0x20
		return c >= 'a' && c <= 'z'
	}
	return false
}

// Server is the loopback API.
type Server struct {
	Addr  string // host:port actually bound
	Token string
	srv   *http.Server
}

// Serve starts the API on addr (use "127.0.0.1:0" for a random port).
func Serve(addr string) (*Server, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("core: API must bind to loopback")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		_ = ln.Close()
		return nil, err
	}
	s := &Server{Addr: ln.Addr().String(), Token: hex.EncodeToString(tok)}
	e.mu.Lock()
	e.token = s.Token
	e.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("/rpc/", s.handleRPC)
	mux.HandleFunc("/stream", s.handleStream)
	mux.HandleFunc("/upload", s.handleUpload)
	mux.HandleFunc("/thumb", s.handleThumb)
	s.srv = &http.Server{
		Handler:           s.guard(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Close stops the server.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}

// guard defeats DNS rebinding: only our own loopback host names are served.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil || (h != "127.0.0.1" && h != "localhost" && h != "[::1]" && h != "::1") {
			http.Error(w, "bad host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authed(r *http.Request) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" {
		tok = r.URL.Query().Get("t") // media players cannot set headers
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.Token)) == 1
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/rpc/")
	okMethod := allowedExact[method]
	for _, p := range allowedPrefixes {
		if strings.HasPrefix(method, p) {
			okMethod = true
		}
	}
	if !okMethod {
		http.Error(w, "method not allowed", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if len(body) > 0 {
		var in map[string]any
		if json.Unmarshal(body, &in) != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if !fsAllowed(in) {
			http.Error(w, "remote not allowed", http.StatusForbidden)
			return
		}
	}
	out, status := librclone.RPC(method, string(body))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, out)
}

// handleStream serves a decrypted file with HTTP Range support. Players seek
// freely and nothing is written to disk.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	v, err := streamVFS(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	p := strings.TrimPrefix(path.Clean("/"+r.URL.Query().Get("p")), "/")
	node, err := v.Stat(p)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if node.IsDir() {
		http.Error(w, "is a directory", http.StatusBadRequest)
		return
	}
	// The directory cache already holds the remote object (with its download
	// link), so there is no extra lookup before the first byte.
	obj, isObj := node.DirEntry().(fs.Object)
	if !isObj {
		http.Error(w, "not a file", http.StatusBadRequest)
		return
	}
	vf, _ := VaultFs(r.Context())
	refresh := func() (fs.Object, error) {
		if vf == nil {
			return nil, errors.New("locked")
		}
		return vf.NewObject(context.Background(), p)
	}
	prof := streamProfile()
	if r.URL.Query().Get("dl") == "1" && r.Header.Get("Range") == "" {
		prof = downloadProfile() // a whole-file download: read ahead hard
	}
	rd := newPrefetchReader(r.Context(), obj, refresh, prof)
	defer func() { _ = rd.Close() }()

	ctype := mime.TypeByExtension(path.Ext(p))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("dl") == "1" {
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(path.Base(p)))
	}
	http.ServeContent(w, r, path.Base(p), node.ModTime(), rd)
}

// handleUpload streams the request body straight into the encrypted vault
// (used by mobile so a shared/picked file need not be copied to local disk).
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		http.Error(w, "PUT only", http.StatusMethodNotAllowed)
		return
	}
	f, err := VaultFs(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	p := strings.TrimPrefix(path.Clean("/"+r.URL.Query().Get("p")), "/")
	if p == "" {
		http.Error(w, "missing p", http.StatusBadRequest)
		return
	}
	if err := f.Mkdir(r.Context(), path.Dir(p)); err != nil && path.Dir(p) != "." {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if r.ContentLength >= 0 {
		_, err = operations.RcatSize(r.Context(), f, p, r.Body, r.ContentLength, time.Now(), nil)
	} else {
		_, err = operations.Rcat(r.Context(), f, p, r.Body, time.Now(), nil)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(0))
	w.WriteHeader(http.StatusNoContent)
}
