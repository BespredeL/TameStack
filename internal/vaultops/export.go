package vaultops

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"

	"tamestack/internal/crypto"
)

const (
	exportMagic      = "TAMESTACK_EXPORT_V1"
	exportIterations = 200000
	exportKeyLen     = 32
	exportSaltLen    = 16
)

// EncryptedEnvelope is a portable AES-256-GCM envelope derived via PBKDF2-HMAC-SHA256.
type EncryptedEnvelope struct {
	Magic      string `json:"magic"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// SealPayload encrypts an arbitrary JSON-serializable payload under password.
func SealPayload(payload []byte, password string) ([]byte, error) {
	if password == "" {
		return nil, fmt.Errorf("password must not be empty")
	}
	salt := make([]byte, exportSaltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}
	key := crypto.DeriveKeyPBKDF2(password, salt, exportIterations, exportKeyLen)
	gcm, err := crypto.NewGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, payload, []byte(exportMagic))
	env := EncryptedEnvelope{
		Magic:      exportMagic,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	return json.MarshalIndent(env, "", "  ")
}

// OpenPayload decrypts and authenticates an EncryptedEnvelope produced by SealPayload.
func OpenPayload(envelopeBytes []byte, password string) ([]byte, error) {
	if password == "" {
		return nil, fmt.Errorf("password must not be empty")
	}
	var env EncryptedEnvelope
	if err := json.Unmarshal(envelopeBytes, &env); err != nil {
		return nil, fmt.Errorf("invalid export envelope: %w", err)
	}
	if env.Magic != exportMagic {
		return nil, fmt.Errorf("unsupported export format: %s", env.Magic)
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil {
		return nil, fmt.Errorf("invalid salt: %w", err)
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, fmt.Errorf("invalid nonce: %w", err)
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("invalid ciphertext: %w", err)
	}
	key := crypto.DeriveKeyPBKDF2(password, salt, exportIterations, exportKeyLen)
	gcm, err := crypto.NewGCM(key)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ct, []byte(exportMagic))
	if err != nil {
		return nil, fmt.Errorf("decryption failed (wrong password or corrupted file): %w", err)
	}
	return plain, nil
}
