package suitekit

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"
	"time"
)

func TestDeterministicEd25519ChecksumsSigningAndVerification(t *testing.T) {
	kp, err := GenerateEd25519KeyPair()
	if err != nil {
		t.Fatalf("GenerateEd25519KeyPair: %v", err)
	}
	if len(kp.KeyID) != 16 {
		t.Fatalf("expected 16-hex-char KeyID, got %q", kp.KeyID)
	}

	// Verify base64 64-byte key, 32-byte seed, and PKCS#8 PEM parsing all produce identical private key.
	parsedB64, err := ParseEd25519PrivateKey([]byte(kp.PrivateKeyB64))
	if err != nil || !bytes.Equal(parsedB64, kp.PrivateKey) {
		t.Fatalf("ParseEd25519PrivateKey(b64) mismatch: err=%v", err)
	}
	seedB64 := base64.StdEncoding.EncodeToString(kp.PrivateKey.Seed())
	parsedSeed, err := ParseEd25519PrivateKey([]byte(seedB64))
	if err != nil || !bytes.Equal(parsedSeed, kp.PrivateKey) {
		t.Fatalf("ParseEd25519PrivateKey(seed) mismatch: err=%v", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(kp.PrivateKey)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	parsedPEM, err := ParseEd25519PrivateKey(privPEM)
	if err != nil || !bytes.Equal(parsedPEM, kp.PrivateKey) {
		t.Fatalf("ParseEd25519PrivateKey(pem) mismatch: err=%v", err)
	}

	spki, err := x509.MarshalPKIXPublicKey(kp.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki})
	parsedPubPEM, err := ParseEd25519PublicKey(pubPEM)
	if err != nil || !bytes.Equal(parsedPubPEM, kp.PublicKey) {
		t.Fatalf("ParseEd25519PublicKey(pem) mismatch: err=%v", err)
	}

	payload := []byte("{\n  \"algorithm\": \"sha256\",\n  \"files\": {\n    \"fdbase-extension.json\": \"abcd\"\n  }\n}\n")
	sig1, doc1, err := SignChecksumsDeterministic(payload, kp.PrivateKey, "", time.Time{})
	if err != nil {
		t.Fatalf("SignChecksumsDeterministic(1): %v", err)
	}
	sig2, _, err := SignChecksumsDeterministic(payload, kp.PrivateKey, "", time.Time{})
	if err != nil {
		t.Fatalf("SignChecksumsDeterministic(2): %v", err)
	}
	if !bytes.Equal(sig1, sig2) {
		t.Fatalf("expected byte-for-byte deterministic signature.ed25519")
	}
	if doc1.Algorithm != SignatureAlgorithmEd25519 || doc1.KeyID != kp.KeyID || doc1.SignedAt != "1970-01-01T00:00:00Z" {
		t.Fatalf("unexpected signature document: %+v", doc1)
	}

	// Verify succeeds on intact payload and fails closed on tampered payload or wrong key.
	verified, err := VerifyChecksumsSignature(payload, sig1, kp.PublicKey)
	if err != nil || verified.KeyID != kp.KeyID {
		t.Fatalf("VerifyChecksumsSignature failed: err=%v doc=%+v", err, verified)
	}
	if _, err := VerifyChecksumsSignature(append(append([]byte(nil), payload...), ' '), sig1, kp.PublicKey); err == nil {
		t.Fatalf("expected tampered checksums.json to fail signature verification")
	}
	otherPub, _, _ := ed25519.GenerateKey(nil)
	if _, err := VerifyChecksumsSignature(payload, sig1, otherPub); err == nil {
		t.Fatalf("expected untrusted public key to fail signature verification")
	}
}
