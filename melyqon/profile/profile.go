// Package profile implements Melyqon's remotely patchable TeraBox endpoint
// profile.
//
// TeraBox changes headers, app ids and a few URL paths from time to time. The
// profile is a tiny JSON document that carries those values. It is published
// as a static file (GitHub Pages / raw.githubusercontent.com, no server cost),
// signed with an Ed25519 key whose public half is compiled into the binary.
// Unsigned, tampered or downgraded profiles are rejected, so a compromised
// static host can at worst serve an old (still valid) profile.
//
// The built-in Default is always used if nothing newer verifies.
package profile

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// Profile holds every value that has historically broken when TeraBox changed.
type Profile struct {
	// Version is monotonically increasing; lower versions are rejected.
	Version int64 `json:"version"`
	// IssuedAt is informational (RFC3339).
	IssuedAt string `json:"issued_at,omitempty"`

	Domain     string `json:"domain"`
	LoginURL   string `json:"login_url,omitempty"`
	UserAgent  string `json:"user_agent"`
	AppID      string `json:"app_id"`
	Channel    string `json:"channel"`
	ClientType string `json:"client_type"`

	// JSTokenStart/End delimit the jsToken inside the landing page HTML.
	JSTokenStart string `json:"js_token_start"`
	JSTokenEnd   string `json:"js_token_end"`

	// Paths overrides API paths, keyed by the path compiled into the client
	// (for example "/api/check/login" -> "/api/check/login2").
	Paths map[string]string `json:"paths,omitempty"`

	// ExtraHeaders are added to every API request.
	ExtraHeaders map[string]string `json:"extra_headers,omitempty"`

	// MinAppVersion lets the profile tell old apps to update (shown in UI).
	MinAppVersion string `json:"min_app_version,omitempty"`
	// Notice is an optional message shown in the app (outage notice, etc).
	Notice string `json:"notice,omitempty"`
}

// Default is compiled in and is the fallback of last resort.
var Default = Profile{
	Version:      1,
	Domain:       "https://www.terabox.com",
	LoginURL:     "https://www.terabox.com/login",
	UserAgent:    "terabox;1.42.2.150;PC;PC-Windows;10.0.22631;WindowsTeraBox",
	AppID:        "250528",
	Channel:      "dubox",
	ClientType:   "0",
	JSTokenStart: "`function%20fn%28a%29%7Bwindow.jsToken%20%3D%20a%7D%3Bfn%28%22",
	JSTokenEnd:   "%22%29`",
}

var current atomic.Pointer[Profile]

func init() {
	p := Default
	current.Store(&p)
}

// Get returns the active profile. Never nil.
func Get() *Profile { return current.Load() }

// Path maps an API path through the active profile's override table.
func (p *Profile) Path(path string) string {
	if p.Paths != nil {
		if v, ok := p.Paths[path]; ok && v != "" {
			return v
		}
	}
	return path
}

// PublicKey is the base64 Ed25519 public key which signs profiles.
// Override at build time:
//
//	-ldflags "-X github.com/rclone/rclone/melyqon/profile.PublicKey=<base64>"
var PublicKey = ""

// URL is where the signed profile is fetched from. Override at build time.
var URL = ""

// Verify checks sig (base64) over raw using the compiled-in public key.
func Verify(raw []byte, sigB64 string) error {
	return verifyWithKey(PublicKey, raw, sigB64)
}

func verifyWithKey(pubB64 string, raw []byte, sigB64 string) error {
	if pubB64 == "" {
		return errors.New("profile: no public key compiled in")
	}
	pub, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("profile: bad public key")
	}
	sig, err := base64.StdEncoding.DecodeString(trimSpace(sigB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("profile: bad signature encoding")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), raw, sig) {
		return errors.New("profile: signature mismatch")
	}
	return nil
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}

// Apply validates and activates a profile if it is newer than the current one.
func Apply(raw []byte, sigB64 string) (*Profile, error) {
	if err := Verify(raw, sigB64); err != nil {
		return nil, err
	}
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("profile: %w", err)
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	if cur := Get(); p.Version < cur.Version {
		return nil, fmt.Errorf("profile: version %d older than active %d", p.Version, cur.Version)
	}
	current.Store(&p)
	return &p, nil
}

func (p *Profile) validate() error {
	if p.Version <= 0 {
		return errors.New("profile: missing version")
	}
	if len(p.Domain) < 12 || p.Domain[:8] != "https://" {
		return errors.New("profile: domain must be https")
	}
	if p.AppID == "" || p.UserAgent == "" {
		return errors.New("profile: missing app_id or user_agent")
	}
	return nil
}

// LoadCached applies the last good profile stored in dir, if any.
func LoadCached(dir string) {
	raw, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		return
	}
	sig, err := os.ReadFile(filepath.Join(dir, "profile.json.sig"))
	if err != nil {
		return
	}
	_, _ = Apply(raw, string(sig)) // re-verified on every start
}

// Refresh downloads, verifies and caches the newest profile.
// It is safe to call periodically; failures leave the active profile alone.
func Refresh(ctx context.Context, dir string) (*Profile, error) {
	if URL == "" {
		return nil, errors.New("profile: no URL configured")
	}
	raw, err := get(ctx, URL)
	if err != nil {
		return nil, err
	}
	sig, err := get(ctx, URL+".sig")
	if err != nil {
		return nil, err
	}
	p, err := Apply(raw, string(sig))
	if err != nil {
		return nil, err
	}
	if dir != "" {
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "profile.json"), raw, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "profile.json.sig"), sig, 0o600)
	}
	return p, nil
}

func get(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("profile: %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<10))
}
