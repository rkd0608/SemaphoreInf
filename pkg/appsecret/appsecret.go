// Package appsecret seals customer registry credentials with an operator key (ADR-058).
// The key comes from the environment only; ciphertext is all that is ever stored.
package appsecret

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// RegistryAuth is a private registry login. It is never logged or returned by the API.
type RegistryAuth struct {
	Server   string `json:"server"`
	Username string `json:"username"`
	Token    string `json:"token"`
}

// Validate refuses incomplete or unsafe credentials.
func (r RegistryAuth) Validate() error {
	if r.Server == "" || r.Username == "" || r.Token == "" || len(r.Server) > 255 {
		return errors.New("registry credentials need server, username and token")
	}
	return nil
}

// Key parses a 32-byte hex operator key.
func Key(hexKey string) ([]byte, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("operator secret key must be 32 bytes of hex")
	}
	return key, nil
}

// Seal encrypts credentials with AES-256-GCM; the nonce is prefixed to the ciphertext.
func Seal(key []byte, auth RegistryAuth) ([]byte, error) {
	if err := auth.Validate(); err != nil {
		return nil, err
	}
	plain, err := json.Marshal(auth)
	if err != nil {
		return nil, err
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plain, nil), nil
}

// Open decrypts sealed credentials.
func Open(key, sealed []byte) (RegistryAuth, error) {
	aead, err := gcm(key)
	if err != nil {
		return RegistryAuth{}, err
	}
	if len(sealed) < aead.NonceSize() {
		return RegistryAuth{}, errors.New("sealed credentials truncated")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		return RegistryAuth{}, errors.New("sealed credentials do not open with this operator key")
	}
	var auth RegistryAuth
	if err := json.Unmarshal(plain, &auth); err != nil {
		return RegistryAuth{}, err
	}
	return auth, auth.Validate()
}

// SealVersion seals a local organization secret with its immutable resource identity.
// A separate key is required from the legacy registry credential key.
func SealVersion(key []byte, organization, app, name, version, value string) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("organization secret key must be 32 bytes")
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	identity, err := json.Marshal([4]string{organization, app, name, version})
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, []byte(value), identity), nil
}

// OpenVersion authenticates the encrypted value against its exact revision-bound resource identity.
func OpenVersion(key []byte, organization, app, name, version string, sealed []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("organization secret key must be 32 bytes")
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("sealed organization secret is truncated")
	}
	identity, err := json.Marshal([4]string{organization, app, name, version})
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], identity)
	if err != nil {
		return nil, errors.New("sealed organization secret could not be authenticated")
	}
	return plain, nil
}

// RuntimeSecret is one plaintext value owned by the caller for a single launch.
type RuntimeSecret struct {
	Name  string
	Value []byte
}

type RuntimeSecretLoader func(context.Context) ([]RuntimeSecret, error)

func ClearRuntimeSecrets(values []RuntimeSecret) {
	for _, value := range values {
		clear(value.Value)
	}
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
