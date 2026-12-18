// Package core is the Melyqon engine: it glues the trimmed rclone engine
// (TeraBox backend + crypt + VFS) to the app. It owns
//
//   - the in-memory remote configuration (no secrets are ever written to disk),
//   - session handling (cookie in, rolled cookie out, expiry signalling),
//   - the zero-config encrypted vault,
//   - a loopback-only HTTP API (RPC, ranged streaming, streaming upload).
//
// The UI keeps secrets in the OS secure store and hands them to the core at
// start-up; the core forgets them when the process exits.
package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"github.com/rclone/rclone/backend/terabox"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/cache"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/log"
	"github.com/rclone/rclone/melyqon/profile"
	"github.com/rclone/rclone/melyqon/vault"
	"github.com/rclone/rclone/vfs"
	"github.com/rclone/rclone/vfs/vfscommon"
)

// Version is set at build time with -ldflags -X.
var Version = "dev"

const (
	rawRemote   = "mtb"    // the plain TeraBox remote
	vaultRemote = "mvault" // crypt remote layered on rawRemote
	dataFolder  = "Melyqon"
)

// Session states.
const (
	SessionNone    = "none"
	SessionOK      = "ok"
	SessionExpired = "expired"
)

// Vault states.
const (
	VaultUnknown  = "unknown"
	VaultNone     = "none"
	VaultLocked   = "locked"
	VaultUnlocked = "unlocked"
)

type engine struct {
	mu        sync.Mutex
	dataDir   string
	cookie    string
	cookieRev int
	session   string
	vaultSt   string
	dek       []byte
	streamVFS *vfs.VFS
	token     string

	uploadThreads int
}

var e = &engine{session: SessionNone, vaultSt: VaultUnknown}

// Options for Init.
type Options struct {
	DataDir       string // non-secret app data (profile cache, vfs cache)
	MemoryLimitMB int    // soft Go heap limit; 0 = default (192)
	Transfers     int    // parallel transfers; 0 = default (4)
	UploadThreads int    // parallel chunks per upload; 0 = default (8)
}

// Init prepares the engine. Safe to call once per process.
func Init(ctx context.Context, o Options) error {
	if o.DataDir == "" {
		return errors.New("core: DataDir required")
	}
	if err := os.MkdirAll(o.DataDir, 0o700); err != nil {
		return err
	}
	e.dataDir = o.DataDir
	e.uploadThreads = o.UploadThreads
	if e.uploadThreads <= 0 {
		e.uploadThreads = 8
	}

	log.InitLogging()
	accounting.Start(ctx)

	mem := o.MemoryLimitMB
	if mem <= 0 {
		mem = 192
	}
	debug.SetMemoryLimit(int64(mem) << 20) // keeps RAM small on phones and PCs
	debug.SetGCPercent(50)

	ci := fs.GetConfig(ctx)
	ci.UserAgent = "Melyqon/" + Version
	ci.Transfers = 4
	if o.Transfers > 0 {
		ci.Transfers = o.Transfers
	}
	ci.Checkers = 8
	ci.BufferSize = 8 << 20
	ci.LowLevelRetries = 6
	ci.LogLevel = fs.LogLevelNotice

	if err := config.SetCacheDir(filepath.Join(o.DataDir, "cache")); err != nil {
		return err
	}

	profile.LoadCached(filepath.Join(o.DataDir, "profile"))
	go func() { // best effort, never blocks start-up
		rctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = profile.Refresh(rctx, filepath.Join(o.DataDir, "profile"))
	}()

	go trimThumbCache() // establishes the running size of the preview cache
	terabox.SetHooks(onAuthFailure, onCookieUpdate)
	registerRC()
	return nil
}

func onAuthFailure(string) {
	diagf("TeraBox rejected the session (errno -6)")
	e.mu.Lock()
	e.session = SessionExpired
	e.mu.Unlock()
}

func onCookieUpdate(_, cookie string) {
	diagf("TeraBox re-issued the session cookie; adopted it")
	e.mu.Lock()
	e.cookie = cookie
	e.cookieRev++
	e.mu.Unlock()
	config.FileSetValue(rawRemote, "cookie", cookie)
}

// ---------------------------------------------------------------- remotes

func setSession(ctx context.Context, cookie string) error {
	config.FileSetValue(rawRemote, "type", "terabox")
	config.FileSetValue(rawRemote, "cookie", cookie)
	if e.uploadThreads > 0 {
		config.FileSetValue(rawRemote, "upload_threads", strconv.Itoa(e.uploadThreads))
	}
	cache.Clear()
	if _, err := fs.NewFs(ctx, rawRemote+":"); err != nil {
		return err // apiCheckLogin failed: cookie is not a live session
	}
	e.mu.Lock()
	e.cookie = cookie
	e.session = SessionOK
	e.cookieRev++
	e.mu.Unlock()
	return nil
}

func rawFs(ctx context.Context) (fs.Fs, error) {
	e.mu.Lock()
	has := e.cookie != ""
	e.mu.Unlock()
	if !has {
		return nil, errors.New("not signed in")
	}
	return fs.NewFs(ctx, rawRemote+":")
}

func activateVault(dek []byte) {
	pw, salt := vault.CryptKeys(dek)
	config.FileSetValue(vaultRemote, "type", "crypt")
	config.FileSetValue(vaultRemote, "remote", rawRemote+":"+dataFolder)
	config.FileSetValue(vaultRemote, "filename_encryption", "standard")
	config.FileSetValue(vaultRemote, "directory_name_encryption", "true")
	// base32: TeraBox treats names case-insensitively, base64 could collide.
	config.FileSetValue(vaultRemote, "filename_encoding", "base32")
	config.FileSetValue(vaultRemote, "password", obscure.MustObscure(pw))
	config.FileSetValue(vaultRemote, "password2", obscure.MustObscure(salt))
	cache.ClearConfig(vaultRemote)
	closeCatalog() // a re-unlock must not leak the previous catalog's timers
	openCatalog(dek)
	invalidateLibrary()

	e.mu.Lock()
	e.dek = append([]byte(nil), dek...)
	e.vaultSt = VaultUnlocked
	if e.streamVFS != nil {
		e.streamVFS.Shutdown()
		e.streamVFS = nil
	}
	e.mu.Unlock()
}

func lockVault() {
	vfMu.Lock()
	vfFile = nil
	vfMu.Unlock()
	closeCatalog()
	clearThumbCache() // decrypted previews never outlive an unlocked session
	invalidateLibrary()
	libMu.Lock()
	libCache = nil // the sealed snapshot on disk stays; memory does not
	libMu.Unlock()
	e.mu.Lock()
	for i := range e.dek {
		e.dek[i] = 0
	}
	e.dek = nil
	if e.vaultSt == VaultUnlocked {
		e.vaultSt = VaultLocked
	}
	if e.streamVFS != nil {
		e.streamVFS.Shutdown()
		e.streamVFS = nil
	}
	e.mu.Unlock()
	config.FileSetValue(vaultRemote, "password", "")
	config.FileSetValue(vaultRemote, "password2", "")
	cache.ClearConfig(vaultRemote)
}

// VaultFs returns the encrypted view of the user's drive.
func VaultFs(ctx context.Context) (fs.Fs, error) {
	e.mu.Lock()
	ok := e.vaultSt == VaultUnlocked
	e.mu.Unlock()
	if !ok {
		return nil, errors.New("vault is locked")
	}
	return fs.NewFs(ctx, vaultRemote+":")
}

func streamVFS(ctx context.Context) (*vfs.VFS, error) {
	f, err := VaultFs(ctx)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.streamVFS == nil {
		opt := vfscommon.Opt
		opt.CacheMode = vfscommon.CacheModeOff // stream straight through: no disk use
		opt.ChunkSize = 16 << 20
		opt.ChunkSizeLimit = 128 << 20
		opt.ReadOnly = true
		opt.DirCacheTime = fs.Duration(5 * time.Minute)
		e.streamVFS = vfs.New(context.Background(), f, &opt)
	}
	return e.streamVFS, nil
}

// Shutdown releases engine resources.
func Shutdown() {
	lockVault()
	if m := mountProvider(); m != nil {
		m.StopAll()
	}
}

// ensure io is used by other files in the package on all builds
var _ = io.EOF
var _ = fmt.Sprintf
var _ = http.StatusOK
