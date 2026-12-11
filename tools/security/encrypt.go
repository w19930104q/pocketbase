package security

import (
	"crypto/aes"
	"crypto/cipher"
	crand "crypto/rand"
	"encoding/base64"
	"io"
)

// Encrypt encrypts "data" with the specified "key" (must be valid 32 char AES key).
//
// This method uses AES-256-GCM block cypher mode.
func Encrypt(data []byte, key string) (string, error) {
	return EncryptWithKey(data, []byte(key))
}

// EncryptWithKey is the same as [Encrypt] but accepts the raw AES key bytes.
//
// The key must be a valid AES key size (16, 24 or 32 bytes; 32 for AES-256).
func EncryptWithKey(data []byte, key []byte) (string, error) {
	gcm, err := NewAESGCM(key)
	if err != nil {
		return "", err
	}

	return gcm.Encrypt(data)
}

// AESGCM is a reusable AES-GCM cipher wrapper.
//
// The wrapped cipher.AEAD is safe for concurrent use, allowing callers to cache
// an instance for many field values instead of recreating the cipher per row.
type AESGCM struct {
	aead cipher.AEAD
}

// NewAESGCM creates a reusable AES-GCM cipher from the provided key bytes.
func NewAESGCM(key []byte) (*AESGCM, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &AESGCM{aead: aead}, nil
}

// Encrypt encrypts data with a random nonce and returns base64(nonce+ciphertext).
func (g *AESGCM) Encrypt(data []byte) (string, error) {
	nonce := make([]byte, g.aead.NonceSize())

	// populates the nonce with a cryptographically secure random sequence
	if _, err := io.ReadFull(crand.Reader, nonce); err != nil {
		return "", err
	}

	cipherByte := g.aead.Seal(nonce, nonce, data, nil)
	result := base64.StdEncoding.EncodeToString(cipherByte)

	return result, nil
}

// Decrypt decrypts encrypted text with key (must be valid 32 chars AES key).
//
// This method uses AES-256-GCM block cypher mode.
func Decrypt(cipherText string, key string) ([]byte, error) {
	return DecryptWithKey(cipherText, []byte(key))
}

// DecryptWithKey is the same as [Decrypt] but accepts the raw AES key bytes.
func DecryptWithKey(cipherText string, key []byte) ([]byte, error) {
	gcm, err := NewAESGCM(key)
	if err != nil {
		return nil, err
	}

	return gcm.Decrypt(cipherText)
}

// Decrypt decrypts base64(nonce+ciphertext) produced by [AESGCM.Encrypt].
func (g *AESGCM) Decrypt(cipherText string) ([]byte, error) {
	nonceSize := g.aead.NonceSize()

	cipherByte, err := base64.StdEncoding.DecodeString(cipherText)
	if err != nil {
		return nil, err
	}

	nonce, cipherByteClean := cipherByte[:nonceSize], cipherByte[nonceSize:]
	return g.aead.Open(nil, nonce, cipherByteClean, nil)
}
