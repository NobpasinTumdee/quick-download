// Package minisign reads and writes minisign keys and signatures
// (https://jedisct1.github.io/minisign/), so release files can be signed
// and verified without the minisign binary, and files signed here verify
// with it.
//
// Formats (all binary fields base64-encoded, integers little-endian):
//
//	public key:  "Ed" | key id (8) | Ed25519 public key (32)
//	secret key:  "Ed" | kdf "\0\0" (unencrypted) | "B2" | salt (32) | ops (8) | mem (8)
//	             | key id (8) | Ed25519 secret key (64) | BLAKE2b-256 checksum (32)
//	signature:   "ED" | key id (8) | Ed25519(BLAKE2b-512(file)) (64)
//	global sig:  Ed25519(signature (64) || trusted comment)
//
// Only unencrypted secret keys (minisign -W) are written or read: the key
// lives outside the repository and, in CI, in an encrypted secret.
package minisign

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/blake2b"
)

const (
	untrusted = "untrusted comment: "
	trusted   = "trusted comment: "
)

// PublicKey is a minisign public key.
type PublicKey struct {
	ID  [8]byte
	Key ed25519.PublicKey
}

// SecretKey is an unencrypted minisign secret key.
type SecretKey struct {
	ID  [8]byte
	Key ed25519.PrivateKey
}

// KeyID formats a key id the way minisign prints it.
func KeyID(id [8]byte) string { return fmt.Sprintf("%016X", binary.LittleEndian.Uint64(id[:])) }

// GenerateKey makes a new key pair.
func GenerateKey() (PublicKey, SecretKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return PublicKey{}, SecretKey{}, err
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return PublicKey{}, SecretKey{}, err
	}
	return PublicKey{ID: id, Key: pub}, SecretKey{ID: id, Key: priv}, nil
}

// Public returns the public half of a secret key.
func (s SecretKey) Public() PublicKey {
	return PublicKey{ID: s.ID, Key: s.Key.Public().(ed25519.PublicKey)}
}

// Encode renders a public key file.
func (p PublicKey) Encode() string {
	raw := append(append([]byte("Ed"), p.ID[:]...), p.Key...)
	return fmt.Sprintf("%sminisign public key %s\n%s\n", untrusted, KeyID(p.ID), base64.StdEncoding.EncodeToString(raw))
}

// Encode renders an unencrypted secret key file.
func (s SecretKey) Encode() string {
	var b bytes.Buffer
	b.WriteString("Ed")
	b.Write([]byte{0, 0}) // no KDF: unencrypted
	b.WriteString("B2")
	b.Write(make([]byte, 32+8+8)) // salt, opslimit, memlimit: unused
	b.Write(s.ID[:])
	b.Write(s.Key)
	sum := s.checksum()
	b.Write(sum[:])
	return fmt.Sprintf("%sminisign unencrypted secret key\n%s\n", untrusted, base64.StdEncoding.EncodeToString(b.Bytes()))
}

func (s SecretKey) checksum() [32]byte {
	h, _ := blake2b.New256(nil)
	h.Write([]byte("Ed"))
	h.Write(s.ID[:])
	h.Write(s.Key)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// payload returns the base64 line of a key or signature file, skipping comments.
func payload(text string) (string, error) {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, untrusted) {
			continue
		}
		return line, nil
	}
	return "", errors.New("minisign: no key data")
}

// ParsePublicKey reads a public key file, or the bare base64 line.
func ParsePublicKey(text string) (PublicKey, error) {
	line, err := payload(text)
	if err != nil {
		return PublicKey{}, err
	}
	raw, err := base64.StdEncoding.DecodeString(line)
	if err != nil || len(raw) != 42 || string(raw[:2]) != "Ed" {
		return PublicKey{}, errors.New("minisign: not an Ed25519 public key")
	}
	var p PublicKey
	copy(p.ID[:], raw[2:10])
	p.Key = ed25519.PublicKey(append([]byte(nil), raw[10:]...))
	return p, nil
}

// ParseSecretKey reads an unencrypted secret key file.
func ParseSecretKey(text string) (SecretKey, error) {
	line, err := payload(text)
	if err != nil {
		return SecretKey{}, err
	}
	raw, err := base64.StdEncoding.DecodeString(line)
	if err != nil || len(raw) != 158 || string(raw[:2]) != "Ed" || string(raw[4:6]) != "B2" {
		return SecretKey{}, errors.New("minisign: not a minisign secret key")
	}
	if raw[2] != 0 || raw[3] != 0 {
		return SecretKey{}, errors.New("minisign: encrypted secret keys are not supported; use an unencrypted key (minisign -G -W)")
	}
	var s SecretKey
	copy(s.ID[:], raw[54:62])
	s.Key = ed25519.PrivateKey(append([]byte(nil), raw[62:126]...))
	want := s.checksum()
	if !bytes.Equal(want[:], raw[126:158]) {
		return SecretKey{}, errors.New("minisign: secret key checksum mismatch")
	}
	return s, nil
}

// Sign returns a .minisig file for data (prehashed "ED" signature).
func Sign(s SecretKey, data []byte, trustedComment, untrustedComment string) string {
	hash := blake2b.Sum512(data)
	sig := ed25519.Sign(s.Key, hash[:])
	raw := append(append([]byte("ED"), s.ID[:]...), sig...)
	global := ed25519.Sign(s.Key, append(append([]byte(nil), sig...), []byte(trustedComment)...))
	if untrustedComment == "" {
		untrustedComment = "signature from quick-download secret key"
	}
	return fmt.Sprintf("%s%s\n%s\n%s%s\n%s\n", untrusted, untrustedComment,
		base64.StdEncoding.EncodeToString(raw), trusted, trustedComment, base64.StdEncoding.EncodeToString(global))
}

// Verify checks a .minisig against data and returns the trusted comment.
// Both prehashed ("ED") and legacy ("Ed") signatures are accepted; the
// trusted comment is always verified.
func Verify(p PublicKey, data []byte, sigFile string) (string, error) {
	lines := []string{}
	for _, l := range strings.Split(strings.ReplaceAll(sigFile, "\r\n", "\n"), "\n") {
		if l = strings.TrimRight(l, " \t"); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) < 4 || !strings.HasPrefix(lines[0], untrusted) || !strings.HasPrefix(lines[2], trusted) {
		return "", errors.New("minisign: malformed signature file")
	}
	raw, err := base64.StdEncoding.DecodeString(lines[1])
	if err != nil || len(raw) != 74 {
		return "", errors.New("minisign: malformed signature")
	}
	var id [8]byte
	copy(id[:], raw[2:10])
	if id != p.ID {
		return "", fmt.Errorf("minisign: signed by key %s, expected %s", KeyID(id), KeyID(p.ID))
	}
	sig := raw[10:]
	var msg []byte
	switch string(raw[:2]) {
	case "ED":
		h := blake2b.Sum512(data)
		msg = h[:]
	case "Ed":
		msg = data
	default:
		return "", errors.New("minisign: unknown signature algorithm")
	}
	if !ed25519.Verify(p.Key, msg, sig) {
		return "", errors.New("minisign: signature verification failed")
	}
	comment := strings.TrimPrefix(lines[2], trusted)
	global, err := base64.StdEncoding.DecodeString(lines[3])
	if err != nil || !ed25519.Verify(p.Key, append(append([]byte(nil), sig...), []byte(comment)...), global) {
		return "", errors.New("minisign: trusted comment verification failed")
	}
	return comment, nil
}
