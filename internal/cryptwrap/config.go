// Package cryptwrap provides a transparent, read-only Rclone / OpenList Crypt
// decryption decorator shared by scanning (zero-byte metadata decryption) and
// archive reading (in-memory streaming decryption above the ciphertext cache).
//
// INVARIANT(§5.1)
package cryptwrap

import (
	"errors"
	"fmt"
	"strings"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
)

const (
	// RcloneCryptHeaderBytes is the fixed 32-byte Rclone crypt file header
	// ("RCLONE\x00\x00" 8-byte magic + 24-byte initial NaCl secretbox nonce).
	RcloneCryptHeaderBytes int64 = 32

	// BlockDataSize is the plaintext payload size of each encrypted block (64 KiB).
	BlockDataSize int64 = 65536

	// BlockHeaderSize is the Poly1305 authentication tag size per block (16 B).
	BlockHeaderSize int64 = 16

	// BlockSize is the ciphertext size of a full encrypted block (65,552 B).
	BlockSize int64 = BlockDataSize + BlockHeaderSize

	// FilenameEncryptionStandard encrypts each path segment with EME + AES.
	FilenameEncryptionStandard = "standard"
	// FilenameEncryptionObfuscate applies simple character rotation obfuscation.
	FilenameEncryptionObfuscate = "obfuscate"
	// FilenameEncryptionOff leaves filenames unencrypted and appends EncryptedSuffix.
	FilenameEncryptionOff = "off"

	// FilenameEncodingBase32 is rclone's default case-insensitive filename encoding.
	FilenameEncodingBase32 = "base32"
	// FilenameEncodingBase64 is OpenList Crypt's default URL-safe base64 encoding.
	FilenameEncodingBase64 = "base64"
	// FilenameEncodingBase32768 uses compact Unicode base32768 encoding.
	FilenameEncodingBase32768 = "base32768"

	// DefaultEncryptedSuffix is rclone's default suffix when filename encryption is off.
	DefaultEncryptedSuffix = ".bin"

	// OpenListObfuscatedPrefix is the prefix OpenList prepends to rclone-obscured passwords.
	OpenListObfuscatedPrefix = "___Obfuscated___"
)

var (
	// ErrInvalidConfig indicates malformed or incomplete Rclone Crypt configuration.
	ErrInvalidConfig = errors.New("cryptwrap: invalid crypt configuration")
	// ErrInvalidPassword indicates a password failed rclone obscure validation.
	ErrInvalidPassword = errors.New("cryptwrap: invalid obscured password")
	// ErrEncryptedFileTooShort indicates a physical ciphertext size cannot hold a valid header.
	ErrEncryptedFileTooShort = errors.New("cryptwrap: ciphertext size does not exceed 32-byte header")
	// ErrNotEncrypted indicates a filename does not decode under the configured crypt cipher.
	ErrNotEncrypted = errors.New("cryptwrap: entry is not a valid encrypted name")
)

// Config holds Rclone / OpenList Crypt decryption parameters for a physical library.
type Config struct {
	Enabled                 bool
	Password                string
	Password2               string
	FilenameEncryption      string
	DirectoryNameEncryption bool
	FilenameEncoding        string
	EncryptedSuffix         string
}

// NormalizeFilenameEncryption canonicalizes filename_encryption mode.
func NormalizeFilenameEncryption(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", FilenameEncryptionStandard:
		return FilenameEncryptionStandard, nil
	case FilenameEncryptionObfuscate:
		return FilenameEncryptionObfuscate, nil
	case FilenameEncryptionOff:
		return FilenameEncryptionOff, nil
	default:
		return "", fmt.Errorf("%w: unsupported filename_encryption %q", ErrInvalidConfig, raw)
	}
}

// NormalizeFilenameEncoding canonicalizes filename_encoding mode.
func NormalizeFilenameEncoding(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", FilenameEncodingBase32:
		return FilenameEncodingBase32, nil
	case FilenameEncodingBase64:
		return FilenameEncodingBase64, nil
	case FilenameEncodingBase32768:
		return FilenameEncodingBase32768, nil
	default:
		return "", fmt.Errorf("%w: unsupported filename_encoding %q", ErrInvalidConfig, raw)
	}
}

// NormalizeEncryptedSuffix normalizes the filename suffix used when filename_encryption == "off".
// An empty suffix defaults to DefaultEncryptedSuffix (".bin") unless "none" is passed.
func NormalizeEncryptedSuffix(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultEncryptedSuffix
	}
	if strings.EqualFold(trimmed, "none") {
		return "none"
	}
	return trimmed
}

// NormalizeObscuredPassword converts a user-supplied password (plaintext, rclone-obscured,
// or OpenList's "___Obfuscated___"-prefixed obscured string) into a validated rclone-obscured
// string suitable for database storage and crypt.NewCipher.
// Error messages never echo password material.
func NormalizeObscuredPassword(raw string, alreadyObscured bool) (string, error) {
	if raw == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, OpenListObfuscatedPrefix) {
		obscured := strings.TrimPrefix(trimmed, OpenListObfuscatedPrefix)
		if obscured == "" {
			return "", fmt.Errorf("%w: empty OpenList obfuscated payload", ErrInvalidPassword)
		}
		if _, err := obscure.Reveal(obscured); err != nil {
			return "", fmt.Errorf("%w: malformed OpenList obfuscated password", ErrInvalidPassword)
		}
		return obscured, nil
	}
	if alreadyObscured {
		if trimmed == "" {
			return "", nil
		}
		if _, err := obscure.Reveal(trimmed); err != nil {
			return "", fmt.Errorf("%w: malformed rclone obscured password", ErrInvalidPassword)
		}
		return trimmed, nil
	}
	obscured, err := obscure.Obscure(raw)
	if err != nil {
		return "", fmt.Errorf("%w: obscure failed", ErrInvalidPassword)
	}
	return obscured, nil
}

// ValidateAndNormalizeConfig validates cfg, normalizes passwords into rclone-obscured form,
// and verifies that upstream rclone crypt.NewCipher accepts the configuration.
func ValidateAndNormalizeConfig(cfg Config, passwordsObscured bool) (Config, error) {
	mode, err := NormalizeFilenameEncryption(cfg.FilenameEncryption)
	if err != nil {
		return Config{}, err
	}
	enc, err := NormalizeFilenameEncoding(cfg.FilenameEncoding)
	if err != nil {
		return Config{}, err
	}
	suffix := NormalizeEncryptedSuffix(cfg.EncryptedSuffix)

	out := Config{
		Enabled:                 cfg.Enabled,
		FilenameEncryption:      mode,
		DirectoryNameEncryption: cfg.DirectoryNameEncryption,
		FilenameEncoding:        enc,
		EncryptedSuffix:         suffix,
	}
	if !cfg.Enabled {
		if cfg.Password != "" {
			pw, err := NormalizeObscuredPassword(cfg.Password, passwordsObscured)
			if err != nil {
				return Config{}, err
			}
			out.Password = pw
		}
		if cfg.Password2 != "" {
			pw2, err := NormalizeObscuredPassword(cfg.Password2, passwordsObscured)
			if err != nil {
				return Config{}, err
			}
			out.Password2 = pw2
		}
		return out, nil
	}

	if cfg.Password == "" {
		return Config{}, fmt.Errorf("%w: password is required when crypt is enabled", ErrInvalidConfig)
	}
	pw, err := NormalizeObscuredPassword(cfg.Password, passwordsObscured)
	if err != nil {
		return Config{}, err
	}
	pw2, err := NormalizeObscuredPassword(cfg.Password2, passwordsObscured)
	if err != nil {
		return Config{}, err
	}
	out.Password = pw
	out.Password2 = pw2

	if _, err := buildCipher(out); err != nil {
		return Config{}, err
	}
	return out, nil
}

func buildCipher(cfg Config) (*crypt.Cipher, error) {
	if !cfg.Enabled {
		return nil, fmt.Errorf("%w: crypt is disabled", ErrInvalidConfig)
	}
	pw, err := NormalizeObscuredPassword(cfg.Password, true)
	if err != nil || pw == "" {
		return nil, fmt.Errorf("%w: primary password invalid", ErrInvalidPassword)
	}
	var pw2 string
	if cfg.Password2 != "" {
		pw2, err = NormalizeObscuredPassword(cfg.Password2, true)
		if err != nil {
			return nil, fmt.Errorf("%w: salt password invalid", ErrInvalidPassword)
		}
	}
	mode, err := NormalizeFilenameEncryption(cfg.FilenameEncryption)
	if err != nil {
		return nil, err
	}
	enc, err := NormalizeFilenameEncoding(cfg.FilenameEncoding)
	if err != nil {
		return nil, err
	}
	dirEnc := "false"
	if cfg.DirectoryNameEncryption {
		dirEnc = "true"
	}
	suffix := NormalizeEncryptedSuffix(cfg.EncryptedSuffix)

	m := configmap.Simple{
		"password":                  pw,
		"password2":                 pw2,
		"filename_encryption":       mode,
		"directory_name_encryption": dirEnc,
		"filename_encoding":         enc,
		"suffix":                    suffix,
	}
	cipher, err := crypt.NewCipher(m)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	return cipher, nil
}
