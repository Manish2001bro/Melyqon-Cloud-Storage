package profile

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func sign(t *testing.T, raw []byte) (pub, sig string) {
	t.Helper()
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pk), base64.StdEncoding.EncodeToString(ed25519.Sign(sk, raw))
}

func TestApplyAndDowngrade(t *testing.T) {
	raw := []byte(`{"version":5,"domain":"https://www.terabox.com","user_agent":"x","app_id":"1","paths":{"/a":"/b"}}`)
	pub, sig := sign(t, raw)
	old := PublicKey
	PublicKey = pub
	defer func() { PublicKey = old }()

	p, err := Apply(raw, sig)
	if err != nil {
		t.Fatal(err)
	}
	if p.Path("/a") != "/b" || p.Path("/z") != "/z" {
		t.Fatal("path override wrong")
	}
	// tamper
	if _, err := Apply(append(raw[:len(raw)-1:len(raw)-1], ' ', '}'), sig); err == nil {
		t.Fatal("tampered profile accepted")
	}
	// downgrade
	low := []byte(`{"version":2,"domain":"https://www.terabox.com","user_agent":"x","app_id":"1"}`)
	pub2, sig2 := sign(t, low)
	PublicKey = pub2
	if _, err := Apply(low, sig2); err == nil {
		t.Fatal("downgrade accepted")
	}
}
