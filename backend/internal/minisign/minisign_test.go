package minisign

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	pub, sec, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub2, err := ParsePublicKey(pub.Encode())
	if err != nil || pub2.ID != pub.ID || !pub2.Key.Equal(pub.Key) {
		t.Fatalf("public key round trip: %v", err)
	}
	sec2, err := ParseSecretKey(sec.Encode())
	if err != nil || sec2.ID != sec.ID || !sec2.Key.Equal(sec.Key) {
		t.Fatalf("secret key round trip: %v", err)
	}

	data := []byte("abc  qd-host-2.0.1.exe\n")
	sig := Sign(sec2, data, "version:2.0.1", "")
	comment, err := Verify(pub2, data, sig)
	if err != nil || comment != "version:2.0.1" {
		t.Fatalf("verify: %q %v", comment, err)
	}

	if _, err := Verify(pub2, append(data, 'x'), sig); err == nil {
		t.Error("tampered data verified")
	}
	tampered := strings.Replace(sig, "version:2.0.1", "version:9.9.9", 1)
	if _, err := Verify(pub2, data, tampered); err == nil {
		t.Error("tampered trusted comment verified")
	}
	other, _, _ := GenerateKey()
	if _, err := Verify(other, data, sig); err == nil {
		t.Error("a signature verified under another key")
	}
}

func TestSecretKeyChecksum(t *testing.T) {
	_, sec, _ := GenerateKey()
	enc := []byte(sec.Encode())
	// Flip one character of the base64 payload's key area.
	lines := strings.Split(string(enc), "\n")
	b := []byte(lines[1])
	b[100] ^= 1
	if b[100] == '+' || b[100] == '/' || b[100] == '=' {
		b[100] = 'A'
	}
	lines[1] = string(b)
	if _, err := ParseSecretKey(strings.Join(lines, "\n")); err == nil {
		t.Error("a corrupted secret key was accepted")
	}
}

// Cross-check with the real minisign binary when QD_MINISIGN points at one.
func TestCompatibleWithMinisign(t *testing.T) {
	bin := os.Getenv("QD_MINISIGN")
	if bin == "" {
		t.Skip("set QD_MINISIGN to a minisign binary to cross-check")
	}
	dir := t.TempDir()
	pub, sec, _ := GenerateKey()
	pubFile := filepath.Join(dir, "k.pub")
	secFile := filepath.Join(dir, "k.key")
	data := filepath.Join(dir, "SHA256SUMS")
	os.WriteFile(pubFile, []byte(pub.Encode()), 0o600)
	os.WriteFile(secFile, []byte(sec.Encode()), 0o600)
	os.WriteFile(data, []byte("deadbeef  file\n"), 0o600)

	// Ours signs, minisign verifies.
	os.WriteFile(data+".minisig", []byte(Sign(sec, []byte("deadbeef  file\n"), "ours", "")), 0o600)
	if out, err := exec.Command(bin, "-Vm", data, "-p", pubFile).CombinedOutput(); err != nil {
		t.Fatalf("minisign rejected our signature: %v\n%s", err, out)
	}
	// minisign signs with our secret key, we verify.
	os.Remove(data + ".minisig")
	if out, err := exec.Command(bin, "-S", "-s", secFile, "-m", data, "-t", "theirs").CombinedOutput(); err != nil {
		t.Fatalf("minisign could not sign with our key: %v\n%s", err, out)
	}
	sig, _ := os.ReadFile(data + ".minisig")
	if c, err := Verify(pub, []byte("deadbeef  file\n"), string(sig)); err != nil || c != "theirs" {
		t.Fatalf("we rejected minisign's signature: %q %v", c, err)
	}
}
