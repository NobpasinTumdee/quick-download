package minisign

import (
	"os"
	"path/filepath"
	"testing"
)

// minisign's own release key, published at https://jedisct1.github.io/minisign/
const jedisct1Key = "RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3"

// Verifies a real minisign release (minisign-0.12-win64.zip and its .minisig,
// downloaded into QD_MINISIGN_RELEASE) with this package: proof that the
// verifier accepts signatures made by the real minisign.
func TestVerifiesARealMinisignRelease(t *testing.T) {
	dir := os.Getenv("QD_MINISIGN_RELEASE")
	if dir == "" {
		t.Skip("set QD_MINISIGN_RELEASE to a folder with minisign-0.12-win64.zip and its .minisig")
	}
	data, err := os.ReadFile(filepath.Join(dir, "minisign-0.12-win64.zip"))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile(filepath.Join(dir, "minisign-0.12-win64.zip.minisig"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(jedisct1Key)
	if err != nil {
		t.Fatal(err)
	}
	comment, err := Verify(pub, data, string(sig))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("trusted comment: %s", comment)
	if _, err := Verify(pub, append(data, 0), string(sig)); err == nil {
		t.Fatal("a modified release verified")
	}
}
