package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "keygen":
		runKeygen()
	case "sign":
		runSign(os.Args[2:])
	case "verify":
		runVerify(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, "Usage:\n  fdbpkg-sign keygen\n  fdbpkg-sign sign -in checksums.json -out signature.ed25519 [-key-file path | -key-b64 b64] [-key-id id] [-signed-at rfc3339]\n  fdbpkg-sign verify -archive pkg.fdbpkg [-pubkey b64-or-path] [-require-signature]\n")
}

func runKeygen() {
	kp, err := suitekit.GenerateEd25519KeyPair()
	if err != nil {
		fatalf("keygen: %v", err)
	}
	raw, _ := json.MarshalIndent(kp, "", "  ")
	fmt.Println(string(raw))
}

func runSign(args []string) {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	inPath := fs.String("in", "", "path to checksums.json")
	outPath := fs.String("out", "", "path to output signature.ed25519")
	keyFile := fs.String("key-file", "", "path to Ed25519 private key (PKCS#8 PEM or base64 32/64 bytes)")
	keyB64 := fs.String("key-b64", "", "base64-encoded Ed25519 private key (32-byte seed or 64-byte key)")
	keyID := fs.String("key-id", "", "optional key_id override (defaults to 16-hex-char SHA-256 of public key)")
	signedAtRaw := fs.String("signed-at", "", "optional RFC3339 timestamp (defaults to 1970-01-01T00:00:00Z for determinism)")
	_ = fs.Parse(args)

	if strings.TrimSpace(*inPath) == "" || strings.TrimSpace(*outPath) == "" {
		fatalf("sign requires -in and -out")
	}

	var keyBytes []byte
	switch {
	case strings.TrimSpace(*keyFile) != "":
		b, err := os.ReadFile(strings.TrimSpace(*keyFile))
		if err != nil {
			fatalf("read -key-file: %v", err)
		}
		keyBytes = b
	case strings.TrimSpace(*keyB64) != "":
		keyBytes = []byte(strings.TrimSpace(*keyB64))
	case strings.TrimSpace(os.Getenv("FDBASE_SIGNING_KEY_B64")) != "":
		keyBytes = []byte(strings.TrimSpace(os.Getenv("FDBASE_SIGNING_KEY_B64")))
	default:
		fatalf("sign requires -key-file, -key-b64, or FDBASE_SIGNING_KEY_B64")
	}

	privKey, err := suitekit.ParseEd25519PrivateKey(keyBytes)
	if err != nil {
		fatalf("parse signing key: %v", err)
	}

	var signedAt time.Time
	if ts := strings.TrimSpace(*signedAtRaw); ts != "" {
		parsed, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			fatalf("parse -signed-at: %v", err)
		}
		signedAt = parsed.UTC()
	}

	checksumsRaw, err := os.ReadFile(strings.TrimSpace(*inPath))
	if err != nil {
		fatalf("read checksums.json: %v", err)
	}

	sigRaw, doc, err := suitekit.SignChecksumsDeterministic(checksumsRaw, privKey, *keyID, signedAt)
	if err != nil {
		fatalf("sign checksums: %v", err)
	}
	if err := os.WriteFile(strings.TrimSpace(*outPath), sigRaw, 0o644); err != nil {
		fatalf("write signature.ed25519: %v", err)
	}
	fmt.Printf("SIGNED %s (key_id=%s)\n", *outPath, doc.KeyID)
}

func runVerify(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	archivePath := fs.String("archive", "", "path to .fdbpkg archive")
	pubKeyArg := fs.String("pubkey", "", "Ed25519 public key (base64, SPKI PEM, or file path)")
	requireSig := fs.Bool("require-signature", false, "require valid signature.ed25519")
	_ = fs.Parse(args)

	if strings.TrimSpace(*archivePath) == "" {
		fatalf("verify requires -archive")
	}
	f, err := os.Open(strings.TrimSpace(*archivePath))
	if err != nil {
		fatalf("open archive: %v", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		fatalf("open gzip: %v", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	files := make(map[string][]byte)
	var checksumsRaw, sigRaw []byte
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fatalf("read tar: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			fatalf("read entry %s: %v", hdr.Name, err)
		}
		switch hdr.Name {
		case suitekit.ChecksumsFileName:
			checksumsRaw = data
		case suitekit.SignatureFileName:
			sigRaw = data
		default:
			files[hdr.Name] = data
		}
	}

	if len(checksumsRaw) == 0 {
		fatalf("archive missing %s", suitekit.ChecksumsFileName)
	}

	// Verify-Before-Parse: verify Ed25519 signature over raw checksums.json BEFORE parsing JSON.
	if *requireSig || strings.TrimSpace(*pubKeyArg) != "" {
		if len(sigRaw) == 0 {
			fatalf("archive missing required %s", suitekit.SignatureFileName)
		}
		rawPub := []byte(strings.TrimSpace(*pubKeyArg))
		if info, statErr := os.Stat(strings.TrimSpace(*pubKeyArg)); statErr == nil && !info.IsDir() {
			b, readErr := os.ReadFile(strings.TrimSpace(*pubKeyArg))
			if readErr != nil {
				fatalf("read -pubkey file: %v", readErr)
			}
			rawPub = b
		}
		pubKey, err := suitekit.ParseEd25519PublicKey(rawPub)
		if err != nil {
			fatalf("parse -pubkey: %v", err)
		}
		doc, err := suitekit.VerifyChecksumsSignature(checksumsRaw, sigRaw, pubKey)
		if err != nil {
			fatalf("verify signature: %v", err)
		}
		fmt.Printf("SIGNATURE_OK %s (key_id=%s)\n", *archivePath, doc.KeyID)
	}

	var envelope struct {
		Algorithm string            `json:"algorithm"`
		Files     map[string]string `json:"files"`
	}
	if err := json.Unmarshal(checksumsRaw, &envelope); err != nil {
		fatalf("parse checksums.json: %v", err)
	}
	if envelope.Algorithm != "sha256" || len(envelope.Files) == 0 {
		fatalf("invalid checksums.json envelope")
	}
	for rel, data := range files {
		want, ok := envelope.Files[rel]
		if !ok {
			fatalf("unlisted archive entry %q", rel)
		}
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if got != want {
			fatalf("checksum mismatch for %q: want %s got %s", rel, want, got)
		}
	}
	for rel := range envelope.Files {
		if _, ok := files[rel]; !ok {
			fatalf("missing file %q listed in checksums.json", rel)
		}
	}
	fmt.Printf("ARCHIVE_OK %s (%d files verified)\n", *archivePath, len(files))
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...)
	os.Exit(1)
}
