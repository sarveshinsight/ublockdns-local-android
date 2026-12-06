package db

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	hkdfSalt       = "ublockdns-db-hkdf-v1"
	hkdfEncInfo    = "ublockdns/aes-256-gcm/v1"
	hkdfMacInfo    = "ublockdns/hmac-sha256/v1"
	dbKeyByteCount = 32
	gcmNonceSize   = 12
	gcmTagSize     = 16
)

var (
	cryptoMu     sync.RWMutex
	masterKey    []byte
	encKey       []byte
	macKey       []byte
	activeKeyDir string
)

func clearEncryptionKeys() {
	cryptoMu.Lock()
	masterKey = nil
	encKey = nil
	macKey = nil
	activeKeyDir = ""
	cryptoMu.Unlock()
}

// InitEncryption loads or generates db_key.bin (0600) in dataDir and derives
// separate AES-256-GCM and HMAC-SHA256 keys using HKDF-SHA256 domain separation.
func InitEncryption(dataDir string) error {
	if dataDir == "" {
		clearEncryptionKeys()
		return fmt.Errorf("data directory is required for encryption initialization")
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		clearEncryptionKeys()
		return fmt.Errorf("failed to create data directory %s: %w", dataDir, err)
	}

	keyPath := filepath.Join(dataDir, "db_key.bin")
	rawKey, err := os.ReadFile(keyPath)
	if err != nil {
		if !os.IsNotExist(err) {
			clearEncryptionKeys()
			return fmt.Errorf("failed to read DB encryption key: %w", err)
		}

		rawKey = make([]byte, dbKeyByteCount)
		if _, randErr := io.ReadFull(rand.Reader, rawKey); randErr != nil {
			clearEncryptionKeys()
			return fmt.Errorf("failed to generate DB encryption key: %w", randErr)
		}

		if writeErr := writeKeyFileAtomic(keyPath, rawKey); writeErr != nil {
			clearEncryptionKeys()
			log.Printf("Failed to save DB encryption key to %s: %v", keyPath, writeErr)
			return fmt.Errorf("failed to save DB encryption key: %w", writeErr)
		}
	} else {
		if len(rawKey) != dbKeyByteCount {
			clearEncryptionKeys()
			return fmt.Errorf("invalid DB encryption key length in %s: got %d, want %d", keyPath, len(rawKey), dbKeyByteCount)
		}
		_ = os.Chmod(keyPath, 0o600)
	}

	derivedEnc, err := hkdf.Key(sha256.New, rawKey, []byte(hkdfSalt), hkdfEncInfo, dbKeyByteCount)
	if err != nil {
		clearEncryptionKeys()
		return fmt.Errorf("failed to derive encryption key: %w", err)
	}
	derivedMac, err := hkdf.Key(sha256.New, rawKey, []byte(hkdfSalt), hkdfMacInfo, dbKeyByteCount)
	if err != nil {
		clearEncryptionKeys()
		return fmt.Errorf("failed to derive MAC key: %w", err)
	}

	cryptoMu.Lock()
	masterKey = append([]byte(nil), rawKey...)
	encKey = derivedEnc
	macKey = derivedMac
	activeKeyDir = dataDir
	cryptoMu.Unlock()

	return nil
}

func writeKeyFileAtomic(keyPath string, key []byte) error {
	dir := filepath.Dir(keyPath)
	tmpFile, err := os.CreateTemp(dir, ".db_key-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(key); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, keyPath); err != nil {
		return err
	}
	cleanup = false
	_ = os.Chmod(keyPath, 0o600)
	return nil
}

func normalizeDomainForHash(domain string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
}

// HashDomain returns a deterministic keyed HMAC-SHA256 hex tag for domain lookups.
func HashDomain(domain string) string {
	norm := normalizeDomainForHash(domain)
	if norm == "" {
		return ""
	}

	cryptoMu.RLock()
	key := macKey
	cryptoMu.RUnlock()

	if len(key) == 0 {
		return ""
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(norm))
	return hex.EncodeToString(mac.Sum(nil))
}

// EncryptDomainRandom encrypts domain using the HKDF-derived encryption key
// and a fresh random 96-bit nonce per encryption.
func EncryptDomainRandom(domain string) string {
	if domain == "" {
		return ""
	}

	cryptoMu.RLock()
	key := encKey
	cryptoMu.RUnlock()

	if len(key) == 0 {
		return ""
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return ""
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return ""
	}

	nonce := make([]byte, gcmNonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return ""
	}

	ciphertext := aesgcm.Seal(nonce, nonce, []byte(domain), nil)
	return base64.StdEncoding.EncodeToString(ciphertext)
}

// EncryptDomain provides legacy deterministic AES-256-GCM encryption using the
// raw master key for backward-compatible lookups and migration tests.
func EncryptDomain(domain string) string {
	if domain == "" {
		return ""
	}

	cryptoMu.RLock()
	key := masterKey
	cryptoMu.RUnlock()

	if len(key) == 0 {
		return ""
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return ""
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return ""
	}

	hash := sha256.Sum256([]byte(domain))
	iv := hash[:gcmNonceSize]

	ciphertext := aesgcm.Seal(iv, iv, []byte(domain), nil)
	return base64.StdEncoding.EncodeToString(ciphertext)
}

// DecryptDomain decrypts both new HKDF random-nonce ciphertexts and legacy
// deterministic master-key ciphertexts. Non-ciphertext strings are returned as-is.
func DecryptDomain(encrypted string) string {
	if encrypted == "" {
		return ""
	}

	ciphertext, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil || len(ciphertext) < gcmNonceSize+gcmTagSize {
		return encrypted
	}

	cryptoMu.RLock()
	eKey := encKey
	mKey := masterKey
	cryptoMu.RUnlock()

	iv := ciphertext[:gcmNonceSize]
	payload := ciphertext[gcmNonceSize:]

	if len(eKey) == dbKeyByteCount {
		if plain, ok := tryDecryptGCM(eKey, iv, payload); ok {
			return plain
		}
	}
	if len(mKey) == dbKeyByteCount {
		if plain, ok := tryDecryptGCM(mKey, iv, payload); ok {
			return plain
		}
	}

	return encrypted
}

func tryDecryptGCM(key, iv, payload []byte) (string, bool) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", false
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", false
	}
	plaintext, err := aesgcm.Open(nil, iv, payload, nil)
	if err != nil {
		return "", false
	}
	return string(plaintext), true
}

func currentKeyDir() string {
	cryptoMu.RLock()
	defer cryptoMu.RUnlock()
	return activeKeyDir
}

func hasEncryptionKeys() bool {
	cryptoMu.RLock()
	defer cryptoMu.RUnlock()
	return len(encKey) == dbKeyByteCount && len(macKey) == dbKeyByteCount
}
