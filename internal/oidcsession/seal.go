package oidcsession

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
)

// newAEAD derives the AES-256-GCM key from the app's session key; the name
// makes the key of one app useless for another.
func newAEAD(key, name string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, []byte(key), nil, "oidcsession "+name+" v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// seal encrypts v; aad is authenticated, so a value sealed for one purpose (or
// one row) is never accepted for another.
func (m *Manager) seal(aad string, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, m.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.RawURLEncoding.EncodeToString(m.aead.Seal(nonce, nonce, plain, []byte(aad))), nil
}

func (m *Manager) open(aad, sealed string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	n := m.aead.NonceSize()
	if err != nil || len(raw) < n {
		return errors.New("malformed sealed value")
	}
	plain, err := m.aead.Open(nil, raw[:n], raw[n:], []byte(aad))
	if err != nil {
		return errors.New("sealed value rejected")
	}
	return json.Unmarshal(plain, v)
}

// Seal encrypts v for one of the app's own cookies or form fields.
func (m *Manager) Seal(purpose string, v any) (string, error) { return m.seal("app:"+purpose, v) }

// Open reads a value sealed by Seal for the same purpose into v.
func (m *Manager) Open(purpose, sealed string, v any) error { return m.open("app:"+purpose, sealed, v) }
