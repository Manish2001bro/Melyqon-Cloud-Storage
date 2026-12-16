// Package browserlogin captures a TeraBox session on desktop.
//
// The user signs in to TeraBox normally in a small dedicated browser window
// (an installed Edge/Chrome/Chromium/Brave in --app mode with a throw-away
// profile). Melyqon reads the session cookies, including the HttpOnly "ndus"
// cookie that JavaScript cannot see, through the browser's DevTools protocol
// on a loopback port, then closes the window and deletes the profile.
//
// The user never copies a cookie or token by hand, and Melyqon never sees
// the password: it is typed into TeraBox's own page.
package browserlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrNoBrowser is returned when no Chromium-family browser is installed.
var ErrNoBrowser = errors.New("browserlogin: no Chromium-based browser (Edge, Chrome, Chromium, Brave) found")

// ErrClosed is returned when the user closes the window before signing in.
var ErrClosed = errors.New("browserlogin: login window was closed before sign-in finished")

// Result is what a successful login yields.
type Result struct {
	Cookie string `json:"cookie"` // "ndus=...; lang=en; ..." ready for the Cookie header
	Domain string `json:"domain"`
}

// FindBrowser locates a usable browser executable.
func FindBrowser() (string, error) {
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
			base := os.Getenv(env)
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(base, `BraveSoftware\Brave-Browser\Application\brave.exe`),
			)
		}
	case "darwin":
		candidates = []string{
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	default:
		for _, n := range []string{"microsoft-edge", "microsoft-edge-stable", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "brave-browser"} {
			if p, err := exec.LookPath(n); err == nil {
				return p, nil
			}
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", ErrNoBrowser
}

type cdpCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

// Login opens loginURL in a small window and blocks until a session cookie
// ("ndus") exists, the window is closed, or ctx ends.
//
// profileDir keeps the browser profile between runs. That is what makes later
// silent refreshes possible (and a re-login instant if the profile is still
// signed in). Pass "" for a throw-away profile that is deleted afterwards.
func Login(ctx context.Context, loginURL, profileDir string) (*Result, error) {
	if err := checkHTTPS(loginURL); err != nil {
		return nil, err
	}
	return run(ctx, profileDir, 0, "--window-size=520,760", "--app="+loginURL)
}

// Refresh re-reads the session in the background with an invisible browser
// that reuses the profile saved by Login. Visiting TeraBox lets the site
// re-issue the cookie; no window appears and the user is not involved. It
// fails (and the app falls back to Login) if the profile was never signed in
// or TeraBox really ended the session.
func Refresh(ctx context.Context, pageURL, profileDir string) (*Result, error) {
	if profileDir == "" {
		return nil, errors.New("browserlogin: no saved profile")
	}
	if _, err := os.Stat(profileDir); err != nil {
		return nil, errors.New("browserlogin: no saved profile")
	}
	if err := checkHTTPS(pageURL); err != nil {
		return nil, err
	}
	rctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	return run(rctx, profileDir, 4*time.Second, "--headless=new", "--disable-gpu", "--mute-audio", pageURL)
}

func checkHTTPS(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return errors.New("browserlogin: URL must be https")
	}
	return nil
}

// run starts the browser and waits for a session cookie. minWait delays the
// answer so a headless page load can finish and rotate the cookie first.
func run(ctx context.Context, profileDir string, minWait time.Duration, extra ...string) (*Result, error) {
	exe, err := FindBrowser()
	if err != nil {
		return nil, err
	}
	dir := profileDir
	if dir == "" {
		dir, err = os.MkdirTemp("", "melyqon-login-*")
		if err != nil {
			return nil, err
		}
		defer removeAllRetry(dir)
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// A stale port file from a previous run would point at a dead browser.
	_ = os.Remove(filepath.Join(dir, "DevToolsActivePort"))

	args := append([]string{
		"--user-data-dir=" + dir,
		"--remote-debugging-port=0",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-sync",
	}, extra...)
	cmd := exec.CommandContext(ctx, exe, args...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-exited
	}()

	wsURL, err := waitDevToolsURL(ctx, dir, exited)
	if err != nil {
		return nil, err
	}
	conn, err := dialWS(wsURL, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	id := 0
	call := func(method string) (json.RawMessage, error) {
		id++
		req, _ := json.Marshal(map[string]any{"id": id, "method": method})
		if err := conn.WriteText(req); err != nil {
			return nil, err
		}
		for {
			raw, err := conn.ReadMessage()
			if err != nil {
				return nil, err
			}
			var resp struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(raw, &resp) != nil || resp.ID != id {
				continue // CDP event or unrelated message
			}
			if resp.Error != nil {
				return nil, errors.New(resp.Error.Message)
			}
			return resp.Result, nil
		}
	}

	started := time.Now()
	tick := time.NewTicker(1500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			return nil, ErrClosed
		case <-tick.C:
		}
		if time.Since(started) < minWait {
			continue
		}
		res, err := call("Storage.getCookies")
		if err != nil {
			continue // page is mid-navigation; try again
		}
		var out struct {
			Cookies []cdpCookie `json:"cookies"`
		}
		if json.Unmarshal(res, &out) != nil {
			continue
		}
		if r := pick(out.Cookies); r != nil {
			_, _ = call("Browser.close")
			return r, nil
		}
	}
}

// pick returns the cookie header for the domain that holds a non-empty ndus.
func pick(all []cdpCookie) *Result {
	domain := ""
	for _, c := range all {
		if c.Name == "ndus" && c.Value != "" && strings.Contains(c.Domain, "terabox") {
			domain = c.Domain
			break
		}
	}
	if domain == "" {
		return nil
	}
	var parts []string
	for _, c := range all {
		if c.Domain == domain || strings.HasSuffix(domain, c.Domain) || strings.HasSuffix(c.Domain, strings.TrimPrefix(domain, ".")) {
			if c.Name != "" && !strings.ContainsAny(c.Value, ";\r\n") {
				parts = append(parts, c.Name+"="+c.Value)
			}
		}
	}
	sort.Strings(parts) // stable output
	return &Result{Cookie: strings.Join(parts, "; "), Domain: strings.TrimPrefix(domain, ".")}
}

// waitDevToolsURL reads Chrome's DevToolsActivePort file.
func waitDevToolsURL(ctx context.Context, dir string, exited <-chan struct{}) (string, error) {
	path := filepath.Join(dir, "DevToolsActivePort")
	deadline := time.After(20 * time.Second)
	for {
		if b, err := os.ReadFile(path); err == nil {
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) >= 2 {
				port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
				if err == nil && port > 0 {
					return fmt.Sprintf("ws://127.0.0.1:%d%s", port, strings.TrimSpace(lines[1])), nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-exited:
			return "", ErrClosed
		case <-deadline:
			return "", errors.New("browserlogin: browser did not expose its DevTools port")
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func removeAllRetry(dir string) {
	for i := 0; i < 10; i++ { // Windows keeps files locked briefly after exit
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}
