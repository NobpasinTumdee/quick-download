// Package logsafe keeps secrets out of host.log and bounds its size.
//
// Everything the host logs goes through Writer, which
//
//   - redacts URLs: the query string and fragment are replaced by "?…" (signed
//     CDN links carry their tokens there: oe=, oh=, sig=, signature=,
//     Expires=, Policy=, X-Amz-Signature=, token=, …), and long token-like
//     path segments become "…" (some CDNs sign the path). Scheme, host and
//     ordinary path segments stay, so a log still says what was fetched;
//   - redacts "Cookie:", "Set-Cookie:" and "Authorization:" header values and
//     well-known secret parameters that appear outside a URL (key=value);
//   - rotates the file: past MaxSize the current log becomes host.log.1 (the
//     previous .1 is dropped), so the logs never take more than 2 × MaxSize.
//
// File paths are kept: they are the user's own and needed to debug.
package logsafe

import (
	"os"
	"regexp"
	"strings"
	"sync"
)

// MaxSize is the size at which host.log is rotated.
const MaxSize = 1 << 20

var (
	urlRe = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>()\[\]{}|\\^` + "`" + `]+`)
	// A header value runs to the end of the line or to a quote.
	headerRe = regexp.MustCompile(`(?i)\b(cookie|set-cookie|authorization|proxy-authorization)(\s*[:=]\s*)[^\r\n"']+`)
	// Secret parameters outside a URL (a URL's whole query is already gone).
	paramRe = regexp.MustCompile(`(?i)\b(oe|oh|sig|lsig|signature|token|access_token|auth|key|policy|expires|x-amz-signature|x-amz-credential|x-amz-security-token|key-pair-id|sessionid|session|sid|csrftoken|ds_user_id|c_user|xs|sp|nonce)=([^\s&"';,]+)`)
	// A path segment that looks like a signature: long, and mixing letters and digits.
	tokenSegRe = regexp.MustCompile(`^[A-Za-z0-9_\-=.~%+]{32,}$`)
)

// Redact returns s with URLs and credentials made safe for a log.
func Redact(s string) string {
	s = urlRe.ReplaceAllStringFunc(s, redactURL)
	s = headerRe.ReplaceAllString(s, "$1$2<redacted>")
	s = paramRe.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasSuffix(m, "=…") {
			return m
		}
		return m[:strings.IndexByte(m, '=')+1] + "…"
	})
	return s
}

// RedactURL is Redact for a single URL (for messages that show one).
func RedactURL(u string) string { return redactURL(u) }

func redactURL(u string) string {
	rest := u
	suffix := ""
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest, suffix = rest[:i], "?…"
	}
	scheme := ""
	if i := strings.Index(rest, "://"); i >= 0 {
		scheme, rest = rest[:i+3], rest[i+3:]
	}
	host, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	// user:password@host
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = "…@" + host[i+1:]
	}
	if path != "" {
		segs := strings.Split(path, "/")
		for i, seg := range segs {
			if tokenSegRe.MatchString(seg) && hasLetterAndDigit(seg) {
				segs[i] = "…"
			}
		}
		path = strings.Join(segs, "/")
	}
	return scheme + host + path + suffix
}

func hasLetterAndDigit(s string) bool {
	var letter, digit bool
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			letter = true
		}
	}
	return letter && digit
}

// Writer is a redacting, size-bounded log file. Safe for concurrent use.
type Writer struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	f       *os.File
	size    int64
}

// Open opens (appending to) the log at path.
func Open(path string, maxSize int64) (*Writer, error) {
	w := &Writer{path: path, maxSize: maxSize}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Writer) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.f, w.size = f, st.Size()
	return nil
}

// Write redacts p and appends it, rotating first when the file would grow
// past the limit. It always reports len(p) so the logger never retries.
func (w *Writer) Write(p []byte) (int, error) {
	line := []byte(Redact(string(p)))
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return len(p), nil
	}
	if w.size > 0 && w.size+int64(len(line)) > w.maxSize {
		w.rotate()
	}
	if w.f == nil {
		return len(p), nil
	}
	n, err := w.f.Write(line)
	w.size += int64(n)
	if err != nil {
		return len(p), err
	}
	return len(p), nil
}

func (w *Writer) rotate() {
	_ = w.f.Close()
	w.f = nil
	old := w.path + ".1"
	_ = os.Remove(old)
	if err := os.Rename(w.path, old); err != nil {
		// Another process may hold it; start over in place rather than grow.
		_ = os.Truncate(w.path, 0)
	}
	_ = w.open()
}

// Close closes the file.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// ScrubFile rewrites a log written before redaction existed (or by an older
// version after a rollback) with every line redacted. It is idempotent and
// changes nothing when nothing needs redacting. The file is rewritten in
// place, so an open Writer keeps appending to it.
func ScrubFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	red := Redact(string(b))
	if red == string(b) {
		return nil
	}
	return os.WriteFile(path, []byte(red), 0o600)
}
