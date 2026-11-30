// Package cookiefile turns browser cookies into a short-lived Netscape
// cookies.txt for yt-dlp.
//
// Why a file instead of `--add-header Cookie:…`: a command line is readable by
// every process of the same user for as long as yt-dlp runs, and the header
// form has no domain, so yt-dlp cannot scope it. The file carries one cookie
// per line with its domain and path, is readable by the current user only, and
// is deleted as soon as the job ends - however it ends.
package cookiefile

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Cookie mirrors the fields of chrome.cookies.Cookie that a cookie jar needs.
type Cookie struct {
	Domain   string `json:"domain"`
	HostOnly bool   `json:"hostOnly,omitempty"`
	Path     string `json:"path"`
	Secure   bool   `json:"secure,omitempty"`
	// HTTPOnly only changes how the line is written (#HttpOnly_ prefix, as
	// browsers export it); yt-dlp strips the prefix and loads the cookie.
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Expires  float64 `json:"expirationDate,omitempty"` // seconds since epoch; 0 = session cookie
}

// prefix names every file this package writes, so a sweep can find leftovers.
const prefix = "cookies-"

// sessionLifetime is the expiry written for session cookies. yt-dlp's jar is
// meant to keep them, but a session cookie is written as an explicit
// near-future expiry so no jar implementation can discard it as "expired".
const sessionLifetime = 24 * time.Hour

// Netscape renders cookies in the Netscape cookies.txt format:
//
//	domain  includeSubdomains  path  secure  expiry  name  value
//
// A cookie whose fields contain a tab or a line break would corrupt the file
// (or smuggle in extra cookies), so it is skipped rather than escaped: the
// format has no escaping.
func Netscape(cookies []Cookie, now time.Time) []byte {
	var b bytes.Buffer
	b.WriteString("# Netscape HTTP Cookie File\n")
	for _, c := range cookies {
		if !clean(c.Domain, c.Path, c.Name, c.Value) || c.Domain == "" || c.Name == "" {
			continue
		}
		domain := c.Domain
		subdomains := "TRUE"
		if c.HostOnly {
			domain = strings.TrimPrefix(domain, ".")
			subdomains = "FALSE"
		} else if !strings.HasPrefix(domain, ".") {
			domain = "." + domain
		}
		path := c.Path
		if path == "" {
			path = "/"
		}
		expires := int64(c.Expires)
		if expires <= 0 {
			expires = now.Add(sessionLifetime).Unix()
		}
		if c.HTTPOnly {
			domain = "#HttpOnly_" + domain
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			domain, subdomains, path, upperBool(c.Secure), expires, c.Name, c.Value)
	}
	return b.Bytes()
}

// Write stores cookies in a new file in dir that only the current user can
// read, and returns its path plus a cleanup func that deletes it. The cleanup
// is safe to call more than once; callers should defer it immediately.
func Write(dir string, cookies []Cookie) (string, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", func() {}, fmt.Errorf("cookie dir: %w", err)
	}
	name := filepath.Join(dir, prefix+strconv.FormatInt(time.Now().UnixNano(), 36)+".txt")
	if err := writePrivate(name, Netscape(cookies, time.Now())); err != nil {
		return "", func() {}, err
	}
	return name, func() { _ = os.Remove(name) }, nil
}

// Sweep deletes cookie files left behind by a process that was killed before
// its cleanup ran. It is meant for host start-up, when no job can be using one.
func Sweep(dir string) int {
	matches, _ := filepath.Glob(filepath.Join(dir, prefix+"*.txt"))
	removed := 0
	for _, m := range matches {
		if os.Remove(m) == nil {
			removed++
		}
	}
	return removed
}

// HeaderFor builds the Cookie header a browser would send to rawURL: only
// cookies whose domain, path and secure flag match, as RFC 6265 section 5.4
// describes. It is used by the built-in HTTP engine, which never puts cookies
// on a command line in the first place.
func HeaderFor(rawURL string, cookies []Cookie) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	reqPath := u.EscapedPath()
	if reqPath == "" {
		reqPath = "/"
	}
	var parts []string
	for _, c := range cookies {
		if c.Name == "" || !clean(c.Name, c.Value) || strings.ContainsAny(c.Name+c.Value, ";") {
			continue
		}
		if c.Secure && u.Scheme != "https" {
			continue
		}
		if !domainMatch(host, strings.ToLower(c.Domain), c.HostOnly) || !pathMatch(reqPath, c.Path) {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

func domainMatch(host, domain string, hostOnly bool) bool {
	domain = strings.TrimPrefix(domain, ".")
	if domain == "" {
		return false
	}
	if hostOnly {
		return host == domain
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func pathMatch(reqPath, cookiePath string) bool {
	if cookiePath == "" || cookiePath == "/" {
		return true
	}
	if reqPath == cookiePath {
		return true
	}
	return strings.HasPrefix(reqPath, cookiePath) &&
		(strings.HasSuffix(cookiePath, "/") || reqPath[len(cookiePath)] == '/')
}

func clean(fields ...string) bool {
	for _, f := range fields {
		if strings.ContainsAny(f, "\t\r\n") {
			return false
		}
	}
	return true
}

// Summary describes cookies for the log: the count, and the names per
// domain, never a value: "5 for .instagram.com (csrftoken, sessionid)".
func Summary(cookies []Cookie) string {
	if len(cookies) == 0 {
		return "none"
	}
	byDomain := map[string][]string{}
	for _, c := range cookies {
		d := c.Domain
		if !c.HostOnly && !strings.HasPrefix(d, ".") {
			d = "." + d
		}
		byDomain[d] = append(byDomain[d], c.Name)
	}
	domains := make([]string, 0, len(byDomain))
	for d := range byDomain {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	parts := make([]string, 0, len(domains))
	for _, d := range domains {
		names := byDomain[d]
		sort.Strings(names)
		parts = append(parts, d+" ("+strings.Join(names, ", ")+")")
	}
	return fmt.Sprintf("%d for %s", len(cookies), strings.Join(parts, "; "))
}

func upperBool(v bool) string {
	if v {
		return "TRUE"
	}
	return "FALSE"
}
