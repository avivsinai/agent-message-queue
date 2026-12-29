package passkey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testFile(t *testing.T) File {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	file, err := OwnerFile()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(file.Path(), home) {
		t.Fatalf("the key file is not in the private home: %s", file.Path())
	}
	return file
}

func testRegistered(t *testing.T, name, host string) Registered {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	return Register(name, Key{CredentialID: b64.EncodeToString([]byte(name)), SPKI: b64.EncodeToString(der), Alg: AlgES256, RPID: host, BackupEligible: true}, time.Now())
}

func TestFileKeepsNamedKeysPerHost(t *testing.T) {
	file := testFile(t)
	if keys, err := file.Keys(); err != nil || len(keys) != 0 {
		t.Fatalf("a missing file = %+v, %v", keys, err)
	}
	laptop, phone := testRegistered(t, "laptop", "localhost"), testRegistered(t, "phone", "board.example")
	for _, key := range []Registered{laptop, phone} {
		if err := file.Add(key); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Add(testRegistered(t, "Laptop", "localhost")); !errors.Is(err, ErrNameInUse) {
		t.Fatalf("a used name: %v", err)
	}
	// The backup flag is part of the key: a synced passkey signs with it.
	if keys, err := file.HostKeys("localhost"); err != nil || len(keys) != 1 || keys[0] != laptop || !keys[0].Key().BackupEligible {
		t.Fatalf("localhost keys = %+v, %v; want %+v", keys, err, laptop)
	}
	if removed, err := file.Remove("laptop"); err != nil || removed != laptop {
		t.Fatalf("removed %+v, %v", removed, err)
	}
	if _, err := file.Remove("laptop"); !errors.Is(err, ErrNoSuchKey) {
		t.Fatalf("second remove: %v", err)
	}
	if keys, err := file.Keys(); err != nil || len(keys) != 1 || keys[0] != phone {
		t.Fatalf("keys after remove = %+v, %v", keys, err)
	}
	if info, err := os.Stat(file.Path()); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode: %v, %v", info, err)
	}
}

// Review finding on the passkey design: a key file that cannot be trusted
// must not read as "no key", and no write may replace it.
func TestFileRefusesAnUntrustedFile(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string){
		"damaged":       func(t *testing.T, path string) { rewrite(t, path, `{"schema":1,"keys":[`) },
		"unknown field": func(t *testing.T, path string) { rewrite(t, path, `{"schema":1,"keys":[],"more":true}`) },
		"other schema":  func(t *testing.T, path string) { rewrite(t, path, `{"schema":2,"keys":[]}`) },
		"symlink": func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "keys.json")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		},
		"open mode": func(t *testing.T, path string) {
			if runtime.GOOS == "windows" {
				t.Skip("Windows has no mode bits")
			}
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			file := testFile(t)
			if err := file.Add(testRegistered(t, "laptop", "localhost")); err != nil {
				t.Fatal(err)
			}
			damage(t, file.Path())
			before, _ := os.ReadFile(file.Path())
			keys, err := file.HostKeys("localhost")
			if err == nil || len(keys) != 0 || !strings.Contains(err.Error(), file.Path()) {
				t.Fatalf("keys = %+v, %v", keys, err)
			}
			if err := file.Add(testRegistered(t, "phone", "localhost")); err == nil {
				t.Fatal("a write replaced the file")
			}
			if after, _ := os.ReadFile(file.Path()); string(after) != string(before) {
				t.Fatal("the refused write changed the file")
			}
		})
	}
}

func rewrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cborBytes(raw []byte) []byte {
	return append(binary.BigEndian.AppendUint16([]byte{0x59}, uint16(len(raw))), raw...)
}

// An authenticator with only RS256 keys registers and signs. A synced key
// keeps its backup flag in every signature.
func TestRS256KeyRegistersAndSigns(t *testing.T) {
	const origin = "http://localhost:1234"
	register := func(bits int) (*rsa.PrivateKey, Key, error) {
		private, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			t.Fatal(err)
		}
		rp := sha256.Sum256([]byte("localhost"))
		auth := append(rp[:], webauthnFlagUP|webauthnFlagUV|webauthnFlagBE|0x40)
		auth = append(auth, make([]byte, 4+16)...)
		auth = append(auth, 0, 1, 'k')
		// {1: 3, 3: -257, -1: n, -2: e}
		auth = append(auth, 0xa4, 0x01, 0x03, 0x03, 0x39, 0x01, 0x00, 0x20)
		auth = append(auth, cborBytes(private.N.Bytes())...)
		auth = append(auth, 0x21, 0x43, 0x01, 0x00, 0x01)
		attestation := []byte("\xa3\x63fmt\x64none\x67attStmt\xa0\x68authData")
		client := []byte(`{"type":"webauthn.create","challenge":"` + b64.EncodeToString([]byte("create")) + `","origin":"` + origin + `","crossOrigin":false}`)
		key, err := VerifyRegistration([]byte("create"), "localhost", origin, client, append(attestation, cborBytes(auth)...))
		return private, key, err
	}
	private, key, err := register(2048)
	if err != nil || key.Alg != AlgRS256 || !key.BackupEligible {
		t.Fatalf("RS256 registration = %+v, %v", key, err)
	}
	client := []byte(`{"type":"webauthn.get","challenge":"` + b64.EncodeToString([]byte("sign")) + `","origin":"` + origin + `","crossOrigin":false}`)
	clientSum, rp := sha256.Sum256(client), sha256.Sum256([]byte("localhost"))
	auth := append(rp[:], webauthnFlagUP|webauthnFlagUV|webauthnFlagBE, 0, 0, 0, 1)
	sum := sha256.Sum256(append(append([]byte{}, auth...), clientSum[:]...))
	signature, err := rsa.SignPKCS1v15(rand.Reader, private, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	verify := func(signature []byte) error {
		return VerifyAssertion(key, []byte("sign"), func(got string) bool { return got == origin }, b64.EncodeToString(auth), b64.EncodeToString(client), b64.EncodeToString(signature))
	}
	if err := verify(signature); err != nil {
		t.Fatal(err)
	}
	signature[10] ^= 1
	if err := verify(signature); err == nil {
		t.Fatal("a changed RS256 signature was accepted")
	}
	if _, _, err := register(1024); err == nil {
		t.Fatal("a 1024-bit RSA key was accepted")
	}
}
