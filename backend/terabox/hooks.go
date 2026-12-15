package terabox

import (
	"net/http"
	"strings"
	"sync"
)

// Melyqon integration hooks.
//
// The embedding application (the Melyqon core) registers callbacks so it can
//   - persist a rolled session cookie into the OS secure store, and
//   - learn that the session died so the UI can silently re-capture it.
var (
	hookMu         sync.RWMutex
	onAuthFailure  func(remote string)
	onCookieUpdate func(remote, cookie string)
)

// SetHooks installs the callbacks. Either may be nil.
func SetHooks(authFailure func(remote string), cookieUpdate func(remote, cookie string)) {
	hookMu.Lock()
	defer hookMu.Unlock()
	onAuthFailure = authFailure
	onCookieUpdate = cookieUpdate
}

func notifyAuthFailure(remote string) {
	hookMu.RLock()
	fn := onAuthFailure
	hookMu.RUnlock()
	if fn != nil {
		go fn(remote)
	}
}

func notifyCookieUpdate(remote, cookie string) {
	hookMu.RLock()
	fn := onCookieUpdate
	hookMu.RUnlock()
	if fn != nil {
		go fn(remote, cookie)
	}
}

// rollCookie looks for a refreshed "ndus" session cookie in resp and, if it
// changed, swaps it into the Cookie header used for later requests. This is
// the "silent background refresh": TeraBox re-issues ndus on normal traffic
// so a long-lived mount keeps itself logged in without any user action.
func (f *Fs) rollCookie(resp *http.Response) {
	var fresh string
	for _, c := range resp.Cookies() {
		if c.Name == "ndus" && c.Value != "" && c.MaxAge >= 0 {
			fresh = c.Value
		}
	}
	if fresh == "" {
		return
	}

	f.cookieMu.Lock()
	cur := f.opt.Cookie
	if strings.Contains(cur, "ndus="+fresh) {
		f.cookieMu.Unlock()
		return
	}
	parts := strings.Split(cur, ";")
	replaced := false
	for i, p := range parts {
		if strings.HasPrefix(strings.TrimSpace(p), "ndus=") {
			parts[i] = " ndus=" + fresh
			replaced = true
		}
	}
	if !replaced {
		parts = append(parts, " ndus="+fresh)
	}
	next := strings.TrimSpace(strings.Join(parts, ";"))
	f.opt.Cookie = next
	f.client.SetHeader("Cookie", next)
	f.cookieMu.Unlock()

	notifyCookieUpdate(f.name, next)
}
