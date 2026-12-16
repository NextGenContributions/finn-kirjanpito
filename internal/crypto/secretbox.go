// Package crypto provides encryption for stored application secrets.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SecretBox encrypts settings using a key supplied by the operator or stored in DataDir.
type SecretBox struct {
	DataDir string
	Key     string
}

func (b SecretBox) masterKey(create bool) ([]byte, error) {
	if b.Key != "" {
		key, err := hex.DecodeString(b.Key)
		if err != nil || len(key) != 32 {
			key, err = base64.StdEncoding.DecodeString(b.Key)
		}
		if err != nil || len(key) != 32 {
			return nil, errors.New("settings encryption key must encode 32 bytes")
		}
		return key, nil
	}
	path := filepath.Join(b.DataDir, "secret.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && create {
		key, err = b.createKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("read settings key: %w", err)
	}
	if len(key) != 32 {
		return nil, errors.New("settings key must be 32 bytes")
	}
	return key, nil
}

func (b SecretBox) createKey(path string) ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(b.DataDir, ".secret-key-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.Write(key); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if err = os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		return os.ReadFile(path)
	} else if err != nil {
		return nil, err
	}
	dir, err := os.Open(b.DataDir)
	if err != nil {
		return nil, err
	}
	err = dir.Sync()
	if closeErr := dir.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return key, nil
}

func (b SecretBox) aead(create bool) (cipher.AEAD, error) {
	master, err := b.masterKey(create)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, master, nil, "finn-kirjanpito-settings-v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt returns a versioned, authenticated ciphertext.
func (b SecretBox) Encrypt(plaintext string) (string, error) {
	aead, err := b.aead(true)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return "v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plaintext), nil)), nil
}

// Decrypt authenticates and decrypts a versioned ciphertext.
func (b SecretBox) Decrypt(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, "v1:") {
		return "", errors.New("unsupported secret ciphertext version")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "v1:"))
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	aead, err := b.aead(false)
	if err != nil {
		return "", err
	}
	if len(data) < aead.NonceSize()+aead.Overhead() {
		return "", errors.New("invalid secret ciphertext")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt secret: %w", err)
	}
	return string(plain), nil
}
