package vault

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	f, dek, rec, err := Create("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := f.Marshal()
	g, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if !g.VerifyDEK(dek) || g.VerifyDEK(bytes.Repeat([]byte{1}, 32)) {
		t.Fatal("VerifyDEK wrong")
	}
	d1, err := g.UnlockPassword("correct horse battery")
	if err != nil || !bytes.Equal(d1, dek) {
		t.Fatalf("password unlock failed: %v", err)
	}
	if _, err := g.UnlockPassword("wrong password!!"); err != ErrBadPassword {
		t.Fatalf("expected ErrBadPassword, got %v", err)
	}
	d2, err := g.UnlockRecovery(rec)
	if err != nil || !bytes.Equal(d2, dek) {
		t.Fatalf("recovery unlock failed: %v", err)
	}
	// tolerant parsing
	if _, err := g.UnlockRecovery("  " + rec[:9] + " " + rec[10:]); err != nil {
		t.Fatalf("recovery formatting tolerance: %v", err)
	}
}

func TestChangePasswordKeepsDEK(t *testing.T) {
	f, dek, _, _ := Create("first passphrase!")
	if err := f.ChangePassword(dek, "second passphrase!"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.UnlockPassword("first passphrase!"); err == nil {
		t.Fatal("old password still works")
	}
	d, err := f.UnlockPassword("second passphrase!")
	if err != nil || !bytes.Equal(d, dek) {
		t.Fatal("DEK changed or unlock failed")
	}
}

func TestWeakPasswordRejected(t *testing.T) {
	if _, _, _, err := Create("123456"); err != ErrWeak {
		t.Fatalf("want ErrWeak, got %v", err)
	}
}

func TestMaliciousKDFRejected(t *testing.T) {
	f, _, _, _ := Create("correct horse battery")
	f.KDF.MemKiB = 4 << 20 // 4 GiB: DoS attempt
	b, _ := f.Marshal()
	if _, err := Parse(b); err != ErrFormat {
		t.Fatalf("want ErrFormat, got %v", err)
	}
}

func TestCryptKeysDeterministicAndDistinct(t *testing.T) {
	dek := bytes.Repeat([]byte{7}, 32)
	p1, s1 := CryptKeys(dek)
	p2, s2 := CryptKeys(dek)
	if p1 != p2 || s1 != s2 || p1 == s1 {
		t.Fatal("derivation wrong")
	}
}

func TestSealOpenLabels(t *testing.T) {
	dek := bytes.Repeat([]byte{9}, 32)
	blob := Seal(dek, "catalog", []byte("hello"))
	if p, err := Open(dek, "catalog", blob); err != nil || string(p) != "hello" {
		t.Fatalf("roundtrip failed: %v", err)
	}
	if _, err := Open(dek, "other", blob); err == nil {
		t.Fatal("label separation broken")
	}
	if _, err := Open(bytes.Repeat([]byte{8}, 32), "catalog", blob); err == nil {
		t.Fatal("wrong DEK accepted")
	}
}
