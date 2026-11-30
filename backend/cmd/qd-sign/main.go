// Command qd-sign makes and checks the minisign signatures of release files.
// It writes and reads standard minisign files, so the minisign tool can
// verify what it signs.
//
//	qd-sign keygen  -p release/minisign.pub -s <OUTSIDE THE REPO>/minisign.key
//	qd-sign sign    -s <key> -m build/out/SHA256SUMS -t "quick-download 2.0.1"
//	qd-sign verify  -p release/minisign.pub -m build/out/SHA256SUMS
//
// The secret key may also come from the QD_MINISIGN_KEY environment variable
// (the key file's contents), as in the release workflow. It is never printed.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/quick-download/backend/internal/minisign"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "qd-sign:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: qd-sign keygen -p pub -s key | sign -s key -m file [-t comment] | verify -p pub -m file")
	os.Exit(2)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	pubPath := fs.String("p", "", "public key file to write")
	secPath := fs.String("s", "", "secret key file to write (keep it OUTSIDE the repository)")
	force := fs.Bool("f", false, "overwrite existing files")
	fs.Parse(args)
	if *pubPath == "" || *secPath == "" {
		return errors.New("keygen needs -p and -s")
	}
	if insideGitRepo(*secPath) {
		return fmt.Errorf("refusing to write a secret key inside a git repository: %s", *secPath)
	}
	for _, p := range []string{*pubPath, *secPath} {
		if _, err := os.Stat(p); err == nil && !*force {
			return fmt.Errorf("%s exists (use -f to overwrite)", p)
		}
	}
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*secPath), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(*secPath, []byte(sec.Encode()), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(*pubPath, []byte(pub.Encode()), 0o644); err != nil {
		return err
	}
	fmt.Printf("key id %s\npublic key: %s\nsecret key: %s\n", minisign.KeyID(pub.ID), *pubPath, *secPath)
	return nil
}

// insideGitRepo reports whether path is under a directory containing .git.
func insideGitRepo(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return false
		}
	}
}

func loadSecret(path string) (minisign.SecretKey, error) {
	text := os.Getenv("QD_MINISIGN_KEY")
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return minisign.SecretKey{}, err
		}
		text = string(b)
	}
	if strings.TrimSpace(text) == "" {
		return minisign.SecretKey{}, errors.New("no secret key: pass -s or set QD_MINISIGN_KEY")
	}
	return minisign.ParseSecretKey(text)
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	secPath := fs.String("s", "", "secret key file (or QD_MINISIGN_KEY)")
	file := fs.String("m", "", "file to sign; writes <file>.minisig")
	comment := fs.String("t", "", "trusted comment")
	fs.Parse(args)
	if *file == "" {
		return errors.New("sign needs -m")
	}
	sec, err := loadSecret(*secPath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	tc := *comment
	if tc == "" {
		tc = "file:" + filepath.Base(*file)
	}
	if err := os.WriteFile(*file+".minisig", []byte(minisign.Sign(sec, data, tc, "")), 0o644); err != nil {
		return err
	}
	fmt.Printf("signed %s with key %s\n", *file, minisign.KeyID(sec.ID))
	return nil
}

func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	pubPath := fs.String("p", "", "public key file")
	file := fs.String("m", "", "signed file (with <file>.minisig next to it)")
	fs.Parse(args)
	pubText, err := os.ReadFile(*pubPath)
	if err != nil {
		return err
	}
	pub, err := minisign.ParsePublicKey(string(pubText))
	if err != nil {
		return err
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(*file + ".minisig")
	if err != nil {
		return err
	}
	comment, err := minisign.Verify(pub, data, string(sig))
	if err != nil {
		return err
	}
	fmt.Printf("signature OK, trusted comment: %s\n", comment)
	return nil
}
