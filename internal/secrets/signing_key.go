package secrets

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

const maxSigningKeyBytes int64 = 64 << 10

var (
	ErrSigningKeyPermission = errors.New("secrets: signing key file permissions must be 0600")
	ErrSigningKeySymlink    = errors.New("secrets: signing key file must not be a symlink")
	ErrSigningKeyInvalid    = errors.New("secrets: invalid signing key")
)

type signingKeyFile struct {
	KeyID      string `json:"key_id"`
	SeedBase64 string `json:"seed_base64"`
}

type ed25519ReceiptSigner struct {
	keyID string
	pub   []byte
	priv  ed25519.PrivateKey
}

func (s *ed25519ReceiptSigner) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

func (s *ed25519ReceiptSigner) PublicKey() []byte {
	if s == nil {
		return nil
	}
	return append([]byte(nil), s.pub...)
}

func (s *ed25519ReceiptSigner) Sign(signingInput []byte) ([]byte, error) {
	if s == nil || len(s.priv) != ed25519.PrivateKeySize {
		return nil, ErrSigningKeyInvalid
	}
	return ed25519.Sign(s.priv, signingInput), nil
}

func (s *ed25519ReceiptSigner) String() string {
	if s == nil {
		return "secrets.ReceiptSigner{nil}"
	}
	return fmt.Sprintf("secrets.ReceiptSigner{key_id:%q}", s.keyID)
}

func (s *ed25519ReceiptSigner) GoString() string {
	return s.String()
}

func DefaultSigningKeyPath() (string, error) {
	if override := strings.TrimSpace(os.Getenv("PARANGSAE_SIGNING_KEY_FILE")); override != "" {
		return filepath.Clean(override), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("secrets: resolve user home dir: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("secrets: empty user home dir")
	}
	return filepath.Join(home, ".config", "parangsae", "receipt_signing.key"), nil
}

func LoadReceiptSigningKey(path string) (forward.ReceiptSigner, error) {
	if strings.TrimSpace(path) == "" {
		resolved, err := DefaultSigningKeyPath()
		if err != nil {
			return nil, err
		}
		path = resolved
	}
	raw, err := ReadSecureFile(path, maxSigningKeyBytes)
	if err != nil {
		return nil, wrapSigningKeyReadError(path, err)
	}
	return parseSigningKeyBytes(raw)
}

func wrapSigningKeyReadError(path string, err error) error {
	switch {
	case errors.Is(err, ErrSecretFileSymlink):
		return fmt.Errorf("%w: %w", ErrSigningKeySymlink, err)
	case errors.Is(err, ErrSecretFilePermission), errors.Is(err, ErrSecretFileInodeChanged):
		return fmt.Errorf("%w: %w", ErrSigningKeyPermission, err)
	case errors.Is(err, ErrSecretFileTooLarge):
		return fmt.Errorf("%w: %w", ErrSigningKeyInvalid, err)
	default:
		return fmt.Errorf("secrets: read signing key %s: %w", path, err)
	}
}

func parseSigningKeyBytes(raw []byte) (forward.ReceiptSigner, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var kf signingKeyFile
	if err := dec.Decode(&kf); err != nil {
		return nil, fmt.Errorf("%w: decode json: %w", ErrSigningKeyInvalid, err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing json data", ErrSigningKeyInvalid)
	}
	if strings.TrimSpace(kf.KeyID) == "" || kf.KeyID != strings.TrimSpace(kf.KeyID) {
		return nil, fmt.Errorf("%w: empty or padded key_id", ErrSigningKeyInvalid)
	}
	seed, err := base64.StdEncoding.DecodeString(kf.SeedBase64)
	if err != nil {
		return nil, fmt.Errorf("%w: decode seed_base64: %w", ErrSigningKeyInvalid, err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: seed length %d, want %d", ErrSigningKeyInvalid, len(seed), ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := make([]byte, ed25519.PublicKeySize)
	copy(pub, priv[ed25519.SeedSize:])
	return &ed25519ReceiptSigner{
		keyID: kf.KeyID,
		pub:   pub,
		priv:  priv,
	}, nil
}
