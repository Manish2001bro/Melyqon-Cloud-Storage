// Package vault implements Melyqon's zero-config client-side encryption key
// management.
//
// Model (the same shape used by password managers):
//
//	DEK  random 32-byte data-encryption key, never leaves the device in clear
//	KEK1 Argon2id(master password, salt)       -> wraps DEK  (WrapPassword)
//	KEK2 HKDF(recovery key)                    -> wraps DEK  (WrapRecovery)
//
// The vault file (salt, KDF parameters, two wrapped copies of the DEK) is
// stored next to the user's data on the cloud account, so a new device only
// needs login + master password. It contains no secret an attacker can use
// without brute-forcing the master password through Argon2id.
//
// File names and contents are then encrypted by rclone's crypt backend using
// keys derived from the DEK with HKDF (see CryptKeys).
package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// RemotePath is where the vault file lives on the cloud account (plaintext).
const RemotePath = "Melyqon-System/vault.json"

// RemoteDir is the folder that holds RemotePath.
const RemoteDir = "Melyqon-System"

// MinPasswordRunes is the minimum master password length. A short PIN is not
// acceptable as the vault password because the vault file is public to anyone
// who can read the account; a PIN can be brute forced offline in minutes.
const MinPasswordRunes = 10

// Errors.
var (
	ErrBadPassword = errors.New("vault: wrong password or recovery key")
	ErrWeak        = fmt.Errorf("vault: master password must be at least %d characters", MinPasswordRunes)
	ErrFormat      = errors.New("vault: unsupported or corrupt vault file")
)

// KDF holds the Argon2id parameters (stored in the file so they can be raised
// later without breaking old vaults).
type KDF struct {
	Alg     string `json:"alg"`
	Salt    []byte `json:"salt"`
	Time    uint32 `json:"t"`
	MemKiB  uint32 `json:"m"`
	Threads uint8  `json:"p"`
}

// File is the on-cloud vault descriptor.
type File struct {
	Version      int    `json:"v"`
	KDF          KDF    `json:"kdf"`
	WrapPassword []byte `json:"wrap_pw"`
	WrapRecovery []byte `json:"wrap_rec"`
	// Check proves a DEK is the right one without needing a password, so the
	// quick-unlock path (DEK from the OS secure store) can be validated.
	Check []byte `json:"check"`
}

// Default KDF cost: ~64 MiB, 3 passes. Works on low-end phones (~0.5-1 s).
func defaultKDF() KDF {
	salt := make([]byte, 16)
	mustRand(salt)
	return KDF{Alg: "argon2id", Salt: salt, Time: 3, MemKiB: 64 * 1024, Threads: 4}
}

func mustRand(b []byte) {
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic("vault: no system randomness: " + err.Error())
	}
}

func (k KDF) validate() error {
	if k.Alg != "argon2id" || len(k.Salt) < 16 || k.Time < 1 || k.Time > 10 ||
		k.MemKiB < 8*1024 || k.MemKiB > 512*1024 || k.Threads < 1 || k.Threads > 16 {
		return ErrFormat
	}
	return nil
}

func (k KDF) key(password string) []byte {
	return argon2.IDKey([]byte(password), k.Salt, k.Time, k.MemKiB, k.Threads, 32)
}

func checkPassword(pw string) error {
	if utf8.RuneCountInString(pw) < MinPasswordRunes {
		return ErrWeak
	}
	return nil
}

func seal(kek, plain []byte, aad string) []byte {
	aead, err := chacha20poly1305.NewX(kek)
	if err != nil {
		panic(err)
	}
	nonce := make([]byte, aead.NonceSize())
	mustRand(nonce)
	return aead.Seal(nonce, nonce, plain, []byte(aad))
}

func open(kek, blob []byte, aad string) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(kek)
	if err != nil {
		return nil, err
	}
	if len(blob) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrFormat
	}
	plain, err := aead.Open(nil, blob[:aead.NonceSize()], blob[aead.NonceSize():], []byte(aad))
	if err != nil {
		return nil, ErrBadPassword
	}
	return plain, nil
}

var recoveryEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

func recoveryKEK(raw []byte) []byte {
	r := hkdf.New(sha256.New, raw, nil, []byte("melyqon/vault/recovery-kek/v1"))
	out := make([]byte, 32)
	if _, err := io.ReadFull(r, out); err != nil {
		panic(err)
	}
	return out
}

// FormatRecovery renders 20 random bytes as XXXX-XXXX-... (32 base32 chars).
func FormatRecovery(raw []byte) string {
	s := recoveryEnc.EncodeToString(raw)
	var parts []string
	for i := 0; i < len(s); i += 4 {
		parts = append(parts, s[i:i+4])
	}
	return strings.Join(parts, "-")
}

// ParseRecovery undoes FormatRecovery, tolerating case, spaces and dashes.
func ParseRecovery(s string) ([]byte, error) {
	s = strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\n", "", "\t", "").Replace(s))
	raw, err := recoveryEnc.DecodeString(s)
	if err != nil || len(raw) != 20 {
		return nil, ErrBadPassword
	}
	return raw, nil
}

// Create makes a brand-new vault. It returns the descriptor to upload, the DEK
// (hand it to the OS secure store) and the human-readable recovery key (show
// once, never store).
func Create(password string) (f *File, dek []byte, recovery string, err error) {
	if err = checkPassword(password); err != nil {
		return
	}
	dek = make([]byte, 32)
	mustRand(dek)
	rec := make([]byte, 20)
	mustRand(rec)

	kdf := defaultKDF()
	f = &File{
		Version:      1,
		KDF:          kdf,
		WrapPassword: seal(kdf.key(password), dek, "melyqon/vault/v1/pw"),
		WrapRecovery: seal(recoveryKEK(rec), dek, "melyqon/vault/v1/rec"),
	}
	f.Check = seal(checkKey(dek), []byte("melyqon-ok"), "melyqon/vault/v1/check")
	return f, dek, FormatRecovery(rec), nil
}

func checkKey(dek []byte) []byte {
	r := hkdf.New(sha256.New, dek, nil, []byte("melyqon/vault/check-key/v1"))
	out := make([]byte, 32)
	if _, err := io.ReadFull(r, out); err != nil {
		panic(err)
	}
	return out
}

// VerifyDEK reports whether dek is the key this vault protects.
func (f *File) VerifyDEK(dek []byte) bool {
	if len(dek) != 32 {
		return false
	}
	p, err := open(checkKey(dek), f.Check, "melyqon/vault/v1/check")
	return err == nil && string(p) == "melyqon-ok"
}

// Parse decodes and sanity-checks a vault file.
func Parse(b []byte) (*File, error) {
	var f File
	if err := json.Unmarshal(b, &f); err != nil || f.Version != 1 {
		return nil, ErrFormat
	}
	if err := f.KDF.validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// Marshal encodes the descriptor.
func (f *File) Marshal() ([]byte, error) { return json.MarshalIndent(f, "", "  ") }

// UnlockPassword returns the DEK for the master password.
func (f *File) UnlockPassword(password string) ([]byte, error) {
	return open(f.KDF.key(password), f.WrapPassword, "melyqon/vault/v1/pw")
}

// UnlockRecovery returns the DEK for a recovery key.
func (f *File) UnlockRecovery(recovery string) ([]byte, error) {
	raw, err := ParseRecovery(recovery)
	if err != nil {
		return nil, err
	}
	return open(recoveryKEK(raw), f.WrapRecovery, "melyqon/vault/v1/rec")
}

// ChangePassword re-wraps the same DEK under a new password and fresh salt.
// No file on the cloud needs re-encrypting.
func (f *File) ChangePassword(dek []byte, newPassword string) error {
	if err := checkPassword(newPassword); err != nil {
		return err
	}
	kdf := defaultKDF()
	f.KDF = kdf
	f.WrapPassword = seal(kdf.key(newPassword), dek, "melyqon/vault/v1/pw")
	return nil
}

// CryptKeys derives the two secrets rclone's crypt backend wants ("password"
// and "password2"/salt) from the DEK. They are returned in clear; the caller
// must obscure them before putting them in a config.
func CryptKeys(dek []byte) (password, salt string) {
	derive := func(info string) string {
		r := hkdf.New(sha256.New, dek, nil, []byte(info))
		out := make([]byte, 32)
		if _, err := io.ReadFull(r, out); err != nil {
			panic(err)
		}
		return base64.RawStdEncoding.EncodeToString(out)
	}
	return derive("melyqon/crypt/password/v1"), derive("melyqon/crypt/salt/v1")
}

// Seal encrypts plain with a key derived from the DEK and a purpose label, so
// app data (catalog, caches) can be stored anywhere, including the cloud
// account, without revealing anything. Distinct labels give distinct keys.
func Seal(dek []byte, label string, plain []byte) []byte {
	return seal(labelKey(dek, label), plain, "melyqon/sealed/"+label)
}

// Open reverses Seal.
func Open(dek []byte, label string, blob []byte) ([]byte, error) {
	return open(labelKey(dek, label), blob, "melyqon/sealed/"+label)
}

func labelKey(dek []byte, label string) []byte {
	r := hkdf.New(sha256.New, dek, nil, []byte("melyqon/label-key/v1/"+label))
	out := make([]byte, 32)
	if _, err := io.ReadFull(r, out); err != nil {
		panic(err)
	}
	return out
}
