package suitekit

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// ChecksumsFileName is the archive-root SHA-256 manifest file inside a .fdbpkg archive.
	ChecksumsFileName = "checksums.json"
	// SignatureFileName is the archive-root Ed25519 signature document covering checksums.json.
	SignatureFileName = "signature.ed25519"
	// SignatureAlgorithmEd25519 identifies Ed25519 archive signatures.
	SignatureAlgorithmEd25519 = "ed25519"
)

var (
	ErrInvalidSigningKey = errors.New("suitekit: invalid ed25519 key")
	ErrInvalidSignature  = errors.New("suitekit: invalid ed25519 signature")
)

// SignatureDocument matches the canonical FDBase signature.ed25519 JSON envelope
// verified by fdbased's Tier-2 supervisor and fitout package verifier.
type SignatureDocument struct {
	Algorithm    string `json:"algorithm"`
	KeyID        string `json:"key_id"`
	SignatureB64 string `json:"signature_b64"`
	SignedAt     string `json:"signed_at"`
}

// SigningKeyPair represents an Ed25519 signing key pair with its canonical 16-hex-char KeyID.
type SigningKeyPair struct {
	PublicKey     ed25519.PublicKey  `json:"-"`
	PrivateKey    ed25519.PrivateKey `json:"-"`
	KeyID         string             `json:"key_id"`
	PublicKeyB64  string             `json:"public_key_b64"`
	PrivateKeyB64 string             `json:"private_key_b64"`
}

// KeyIDFromEd25519PublicKey returns the first 16 lowercase hex chars of SHA-256(pub).
func KeyIDFromEd25519PublicKey(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// GenerateEd25519KeyPair creates a fresh Ed25519 key pair.
func GenerateEd25519KeyPair() (*SigningKeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ed25519 keypair: %w", err)
	}
	return &SigningKeyPair{
		PublicKey:     pub,
		PrivateKey:    priv,
		KeyID:         KeyIDFromEd25519PublicKey(pub),
		PublicKeyB64:  base64.StdEncoding.EncodeToString(pub),
		PrivateKeyB64: base64.StdEncoding.EncodeToString(priv),
	}, nil
}

// ParseEd25519PrivateKey parses a PKCS#8 PEM, base64-encoded 32-byte seed or 64-byte key,
// or raw 32/64-byte Ed25519 private key.
func ParseEd25519PrivateKey(raw []byte) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty private key", ErrInvalidSigningKey)
	}
	if strings.HasPrefix(trimmed, "-----BEGIN ") {
		block, _ := pem.Decode([]byte(trimmed))
		if block == nil {
			return nil, fmt.Errorf("%w: invalid PEM block", ErrInvalidSigningKey)
		}
		keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: parse PKCS#8 private key: %v", ErrInvalidSigningKey, err)
		}
		priv, ok := keyAny.(ed25519.PrivateKey)
		if !ok || len(priv) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("%w: PEM key is not Ed25519", ErrInvalidSigningKey)
		}
		return priv, nil
	}
	if dec, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
		switch len(dec) {
		case ed25519.PrivateKeySize:
			return ed25519.PrivateKey(dec), nil
		case ed25519.SeedSize:
			return ed25519.NewKeyFromSeed(dec), nil
		}
	}
	switch len(raw) {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(append([]byte(nil), raw...)), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	default:
		return nil, fmt.Errorf("%w: expected PKCS#8 PEM or base64 32/64-byte Ed25519 private key", ErrInvalidSigningKey)
	}
}

// ParseEd25519PublicKey parses an SPKI PEM, base64-encoded 32-byte public key, or raw 32-byte public key.
func ParseEd25519PublicKey(raw []byte) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty public key", ErrInvalidSigningKey)
	}
	if strings.HasPrefix(trimmed, "-----BEGIN ") {
		block, _ := pem.Decode([]byte(trimmed))
		if block == nil {
			return nil, fmt.Errorf("%w: invalid PEM block", ErrInvalidSigningKey)
		}
		pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: parse SPKI public key: %v", ErrInvalidSigningKey, err)
		}
		pub, ok := pubAny.(ed25519.PublicKey)
		if !ok || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: PEM key is not Ed25519", ErrInvalidSigningKey)
		}
		return pub, nil
	}
	if dec, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(dec) == ed25519.PublicKeySize {
		return ed25519.PublicKey(dec), nil
	}
	if len(raw) == ed25519.PublicKeySize {
		return ed25519.PublicKey(append([]byte(nil), raw...)), nil
	}
	return nil, fmt.Errorf("%w: expected SPKI PEM or base64 32-byte Ed25519 public key", ErrInvalidSigningKey)
}

// SignChecksumsDeterministic signs the raw checksums.json bytes with privKey and emits
// canonical signature.ed25519 JSON bytes. When signedAt is zero, it defaults to
// 1970-01-01T00:00:00Z for byte-for-byte deterministic archive builds.
func SignChecksumsDeterministic(checksumsJSON []byte, privKey ed25519.PrivateKey, keyID string, signedAt time.Time) ([]byte, *SignatureDocument, error) {
	if len(checksumsJSON) == 0 {
		return nil, nil, fmt.Errorf("%w: checksums payload is empty", ErrInvalidSignature)
	}
	if len(privKey) != ed25519.PrivateKeySize {
		return nil, nil, fmt.Errorf("%w: invalid ed25519 private key length %d", ErrInvalidSigningKey, len(privKey))
	}
	pub, ok := privKey.Public().(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, nil, fmt.Errorf("%w: failed to derive public key", ErrInvalidSigningKey)
	}
	kid := strings.TrimSpace(keyID)
	if kid == "" {
		kid = KeyIDFromEd25519PublicKey(pub)
	}
	if signedAt.IsZero() {
		signedAt = time.Unix(0, 0).UTC()
	}
	sig := ed25519.Sign(privKey, checksumsJSON)
	doc := &SignatureDocument{
		Algorithm:    SignatureAlgorithmEd25519,
		KeyID:        kid,
		SignatureB64: base64.StdEncoding.EncodeToString(sig),
		SignedAt:     signedAt.UTC().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("marshal signature.ed25519: %w", err)
	}
	raw = append(raw, '\n')
	return raw, doc, nil
}

// VerifyChecksumsSignature verifies a canonical signature.ed25519 document over raw checksums.json bytes.
func VerifyChecksumsSignature(checksumsJSON, sigJSON []byte, pubKey ed25519.PublicKey) (*SignatureDocument, error) {
	if len(sigJSON) == 0 {
		return nil, fmt.Errorf("%w: empty signature document", ErrInvalidSignature)
	}
	if len(pubKey) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: invalid ed25519 public key length %d", ErrInvalidSigningKey, len(pubKey))
	}
	var doc SignatureDocument
	if err := json.Unmarshal(sigJSON, &doc); err != nil {
		return nil, fmt.Errorf("%w: parse signature.ed25519: %v", ErrInvalidSignature, err)
	}
	if strings.ToLower(strings.TrimSpace(doc.Algorithm)) != SignatureAlgorithmEd25519 {
		return nil, fmt.Errorf("%w: unsupported algorithm %q", ErrInvalidSignature, doc.Algorithm)
	}
	derivedID := KeyIDFromEd25519PublicKey(pubKey)
	if doc.KeyID != "" && doc.KeyID != derivedID {
		return nil, fmt.Errorf("%w: key_id %q does not match public key %q", ErrInvalidSignature, doc.KeyID, derivedID)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(doc.SignatureB64))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, fmt.Errorf("%w: malformed ed25519 signature bytes", ErrInvalidSignature)
	}
	if !ed25519.Verify(pubKey, checksumsJSON, sigBytes) {
		return nil, fmt.Errorf("%w: signature mismatch", ErrInvalidSignature)
	}
	return &doc, nil
}
