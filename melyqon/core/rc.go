package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rclone/rclone/backend/terabox/api"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/fs/rc"
	"github.com/rclone/rclone/melyqon/browserlogin"
	"github.com/rclone/rclone/melyqon/profile"
	"github.com/rclone/rclone/melyqon/vault"
)

var registered bool

func fail(code, msg string) rc.Params {
	return rc.Params{"ok": false, "code": code, "message": msg}
}

func ok(kv ...any) rc.Params {
	p := rc.Params{"ok": true}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i].(string)] = kv[i+1]
	}
	return p
}

func registerRC() {
	if registered {
		return
	}
	registered = true
	add := func(path, title string, fn rc.Func) {
		rc.Add(rc.Call{Path: "melyqon/" + path, Title: title, Fn: fn})
	}
	add("state", "Engine state", rcState)
	add("diag/log", "Recent engine events (no secrets)", rcDiagLog)
	add("profile/refresh", "Fetch the signed endpoint profile now", rcProfileRefresh)
	add("session/set", "Install a session cookie and verify it", rcSessionSet)
	add("session/export", "Return the current (possibly rolled) cookie", rcSessionExport)
	add("session/clear", "Forget the session", rcSessionClear)
	add("session/browserLogin", "Desktop: sign in via a browser window", rcBrowserLogin)
	add("session/silentRefresh", "Desktop: refresh the session with an invisible browser", rcSessionSilentRefresh)
	add("vault/status", "Does an encrypted vault exist on this account?", rcVaultStatus)
	add("vault/create", "Create the vault", rcVaultCreate)
	add("vault/unlock", "Unlock with password, recovery key or device key", rcVaultUnlock)
	add("vault/lock", "Lock the vault", rcVaultLock)
	add("vault/changePassword", "Change the master password", rcVaultChangePassword)
	add("upload/check", "Detect files that are already in the vault", rcUploadCheck)
	add("upload/start", "Upload one file (streams + hashes in a single pass)", rcUploadStart)
	add("upload/status", "Upload progress", rcUploadStatus)
	add("upload/cancel", "Cancel an upload", rcUploadCancel)
	add("library/list", "Flat decrypted listing of the whole vault", rcLibraryList)
	add("catalog/move", "Record a rename", rcCatalogMove)
	add("catalog/forget", "Record a delete", rcCatalogForget)
	add("thumb/put", "Store an encrypted thumbnail", rcThumbPut)
	add("cache/info", "Size of the on-device preview cache", rcCacheInfo)
	add("cache/clear", "Empty the on-device preview cache", rcCacheClear)
	add("mount/start", "Mount the vault as a drive (desktop)", rcMountStart)
	add("mount/stop", "Unmount", rcMountStop)
}

func rcState(ctx context.Context, in rc.Params) (rc.Params, error) {
	e.mu.Lock()
	out := rc.Params{
		"version":   Version,
		"session":   e.session,
		"vault":     e.vaultSt,
		"cookieRev": e.cookieRev,
	}
	e.mu.Unlock()
	pr := profile.Get()
	out["profileVersion"] = pr.Version
	out["notice"] = pr.Notice
	out["loginUrl"] = pr.LoginURL
	out["minAppVersion"] = pr.MinAppVersion
	mounts := []MountInfo{}
	if m := mountProvider(); m != nil {
		out["mountSupported"] = true
		mounts = m.List()
	} else {
		out["mountSupported"] = false
	}
	out["mounts"] = mounts
	return out, nil
}

func rcProfileRefresh(ctx context.Context, in rc.Params) (rc.Params, error) {
	p, err := profile.Refresh(ctx, e.dataDir+"/profile")
	if err != nil {
		return fail("profile_unavailable", err.Error()), nil
	}
	return ok("version", p.Version), nil
}

// isAuthError separates "TeraBox says this session is dead" from a network or
// server hiccup. Only the first may log the user out; the second must not.
func isAuthError(err error) bool {
	return err != nil && api.ErrIsNum(err, -6)
}

func rcSessionSet(ctx context.Context, in rc.Params) (rc.Params, error) {
	cookie, err := in.GetString("cookie")
	if err != nil {
		return nil, err
	}
	defer timed("session/set")()
	// Never wait minutes on a bad network: fail fast, the app retries.
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := setSession(cctx, cookie); err != nil {
		diagf("session/set failed: %v", err)
		if isAuthError(err) {
			e.mu.Lock()
			e.session = SessionExpired
			e.mu.Unlock()
			return fail("session_invalid", err.Error()), nil
		}
		return fail("network", err.Error()), nil
	}
	return ok(), nil
}

func rcSessionExport(ctx context.Context, in rc.Params) (rc.Params, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cookie == "" {
		return fail("no_session", "not signed in"), nil
	}
	return ok("cookie", e.cookie, "cookieRev", e.cookieRev), nil
}

func rcSessionClear(ctx context.Context, in rc.Params) (rc.Params, error) {
	lockVault()
	if m := mountProvider(); m != nil {
		m.StopAll()
	}
	e.mu.Lock()
	e.cookie, e.session, e.vaultSt = "", SessionNone, VaultUnknown
	e.mu.Unlock()
	vfMu.Lock()
	vfFile = nil
	vfMu.Unlock()
	_ = os.RemoveAll(browserProfileDir()) // signing out also forgets the browser session
	_ = os.Remove(libraryFile())
	_ = os.Remove(filepath.Join(e.dataDir, "catalog.mqc"))
	return ok(), nil
}

func rcBrowserLogin(ctx context.Context, in rc.Params) (rc.Params, error) {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	res, err := browserlogin.Login(lctx, profile.Get().LoginURL, browserProfileDir())
	switch {
	case errors.Is(err, browserlogin.ErrNoBrowser):
		return fail("no_browser", err.Error()), nil
	case errors.Is(err, browserlogin.ErrClosed):
		return fail("cancelled", err.Error()), nil
	case err != nil:
		return fail("login_failed", err.Error()), nil
	}
	if err := setSession(ctx, res.Cookie); err != nil {
		return fail("session_invalid", err.Error()), nil
	}
	return ok("cookie", res.Cookie), nil
}

// browserProfileDir is where the desktop sign-in browser keeps its profile, so
// a later silent refresh can reuse the signed-in session. The browser encrypts
// its cookie store with the operating system's keystore.
func browserProfileDir() string { return filepath.Join(e.dataDir, "browser-profile") }

func rcSessionSilentRefresh(ctx context.Context, in rc.Params) (rc.Params, error) {
	// Hold off if a refresh is already running.
	if !refreshMu.TryLock() {
		return fail("busy", "refresh already running"), nil
	}
	defer refreshMu.Unlock()
	res, err := browserlogin.Refresh(ctx, profile.Get().Domain+"/main", browserProfileDir())
	if err != nil {
		return fail("refresh_failed", err.Error()), nil
	}
	if err := setSession(ctx, res.Cookie); err != nil {
		return fail("session_invalid", err.Error()), nil
	}
	return ok("cookie", res.Cookie), nil
}

var refreshMu sync.Mutex

// ------------------------------------------------------------------ vault

var errNoVault = errors.New("no vault")

var (
	vfMu   sync.Mutex
	vfFile *vault.File
	vfAt   time.Time
)

func cachedVaultFile() *vault.File {
	vfMu.Lock()
	defer vfMu.Unlock()
	if vfFile != nil && time.Since(vfAt) < 2*time.Minute {
		return vfFile
	}
	return nil
}

func storeVaultFile(f *vault.File) {
	vfMu.Lock()
	vfFile, vfAt = f, time.Now()
	vfMu.Unlock()
}

// readVaultFile fetches the vault descriptor. status -> unlock used to read it
// twice over the network; the second read now comes from memory.
func readVaultFile(ctx context.Context) (*vault.File, error) {
	if c := cachedVaultFile(); c != nil {
		return c, nil
	}
	defer timed("vault file read")()
	vf, err := readVaultFileRemote(ctx)
	if err == nil {
		storeVaultFile(vf)
	}
	return vf, err
}

func readVaultFileRemote(ctx context.Context) (*vault.File, error) {
	f, err := rawFs(ctx)
	if err != nil {
		return nil, err
	}
	// Prefer the main file; fall back to .new if a password change was
	// interrupted between upload and rename.
	for _, name := range []string{vault.RemotePath, vault.RemotePath + ".new"} {
		o, err := f.NewObject(ctx, name)
		if err != nil {
			if errors.Is(err, fs.ErrorObjectNotFound) || errors.Is(err, fs.ErrorDirNotFound) {
				continue
			}
			return nil, err
		}
		r, err := o.Open(ctx)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(r, 64<<10))
		_ = r.Close()
		if err != nil {
			return nil, err
		}
		return vault.Parse(b)
	}
	return nil, errNoVault
}

func writeVaultFile(ctx context.Context, vf *vault.File) error {
	f, err := rawFs(ctx)
	if err != nil {
		return err
	}
	b, err := vf.Marshal()
	if err != nil {
		return err
	}
	if err := f.Mkdir(ctx, vault.RemoteDir); err != nil {
		return err
	}
	tmp := vault.RemotePath + ".new"
	if old, err := f.NewObject(ctx, tmp); err == nil {
		_ = old.Remove(ctx)
	}
	if _, err := operations.Rcat(ctx, f, tmp, io.NopCloser(bytes.NewReader(b)), time.Now(), nil); err != nil {
		return err
	}
	if cur, err := f.NewObject(ctx, vault.RemotePath); err == nil {
		if err := cur.Remove(ctx); err != nil {
			return err
		}
	}
	if err := operations.MoveFile(ctx, f, f, vault.RemotePath, tmp); err != nil {
		return err
	}
	storeVaultFile(vf)
	return nil
}

func rcVaultStatus(ctx context.Context, in rc.Params) (rc.Params, error) {
	_, err := readVaultFile(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case errors.Is(err, errNoVault):
		e.vaultSt = VaultNone
		return ok("exists", false), nil
	case err != nil:
		return fail("vault_unreadable", err.Error()), nil
	}
	if e.vaultSt != VaultUnlocked {
		e.vaultSt = VaultLocked
	}
	return ok("exists", true), nil
}

func rcVaultCreate(ctx context.Context, in rc.Params) (rc.Params, error) {
	pw, err := in.GetString("password")
	if err != nil {
		return nil, err
	}
	// Creating must look at the real account, never at a cached copy.
	if _, err := readVaultFileRemote(ctx); err == nil {
		return fail("vault_exists", "a vault already exists on this account"), nil
	} else if !errors.Is(err, errNoVault) {
		return fail("vault_unreadable", err.Error()), nil
	}
	vf, dek, recovery, err := vault.Create(pw)
	if errors.Is(err, vault.ErrWeak) {
		return fail("weak_password", err.Error()), nil
	} else if err != nil {
		return nil, err
	}
	if err := writeVaultFile(ctx, vf); err != nil {
		return nil, err
	}
	f, err := rawFs(ctx)
	if err != nil {
		return nil, err
	}
	if err := f.Mkdir(ctx, dataFolder); err != nil {
		return nil, err
	}
	activateVault(dek)
	return ok("recoveryKey", recovery, "dek", base64.StdEncoding.EncodeToString(dek)), nil
}

func rcVaultUnlock(ctx context.Context, in rc.Params) (rc.Params, error) {
	vf, err := readVaultFile(ctx)
	if errors.Is(err, errNoVault) {
		return fail("no_vault", "no vault on this account"), nil
	} else if err != nil {
		return fail("vault_unreadable", err.Error()), nil
	}
	var dek []byte
	switch {
	case in["password"] != nil:
		pw, _ := in.GetString("password")
		dek, err = vf.UnlockPassword(pw)
	case in["recoveryKey"] != nil:
		rk, _ := in.GetString("recoveryKey")
		dek, err = vf.UnlockRecovery(rk)
	case in["dek"] != nil:
		s, _ := in.GetString("dek")
		dek, err = base64.StdEncoding.DecodeString(s)
		if err == nil && !vf.VerifyDEK(dek) {
			err = vault.ErrBadPassword
		}
	default:
		return nil, rc.ErrParamNotFound("password")
	}
	if err != nil {
		return fail("bad_password", err.Error()), nil
	}
	activateVault(dek)
	return ok("dek", base64.StdEncoding.EncodeToString(dek)), nil
}

func rcVaultLock(ctx context.Context, in rc.Params) (rc.Params, error) {
	if m := mountProvider(); m != nil {
		m.StopAll()
	}
	lockVault()
	return ok(), nil
}

func rcVaultChangePassword(ctx context.Context, in rc.Params) (rc.Params, error) {
	pw, err := in.GetString("newPassword")
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	dek := append([]byte(nil), e.dek...)
	e.mu.Unlock()
	if len(dek) == 0 {
		return fail("locked", "unlock the vault first"), nil
	}
	vf, err := readVaultFile(ctx)
	if err != nil {
		return fail("vault_unreadable", err.Error()), nil
	}
	if err := vf.ChangePassword(dek, pw); err != nil {
		return fail("weak_password", err.Error()), nil
	}
	if err := writeVaultFile(ctx, vf); err != nil {
		return nil, err
	}
	return ok(), nil
}

// ------------------------------------------------------------------ mount

func rcMountStart(ctx context.Context, in rc.Params) (rc.Params, error) {
	m := mountProvider()
	if m == nil {
		return fail("unsupported", "mounting is not available on this platform"), nil
	}
	f, err := VaultFs(ctx)
	if err != nil {
		return fail("locked", err.Error()), nil
	}
	mountPoint, _ := in.GetString("mountPoint")
	opts := MountOptions{CacheMode: "writes", VolumeName: "Melyqon Cloud Storage"}
	if v, err := in.GetString("cacheMode"); err == nil && (v == "writes" || v == "full") {
		opts.CacheMode = v
	}
	if v, err := in.GetInt64("cacheMaxSize"); err == nil && v > 0 {
		opts.CacheMaxSize = v
	}
	if v, err := in.GetBool("readOnly"); err == nil {
		opts.ReadOnly = v
	}
	// Mount uses a context that outlives this RPC call.
	actual, err := m.Start(context.Background(), f, mountPoint, opts)
	if err != nil {
		return fail("mount_failed", err.Error()), nil
	}
	return ok("mountPoint", actual), nil
}

func rcMountStop(ctx context.Context, in rc.Params) (rc.Params, error) {
	m := mountProvider()
	if m == nil {
		return fail("unsupported", "mounting is not available on this platform"), nil
	}
	mountPoint, err := in.GetString("mountPoint")
	if err != nil {
		return nil, err
	}
	if err := m.Stop(mountPoint); err != nil {
		return fail("unmount_failed", err.Error()), nil
	}
	return ok(), nil
}
