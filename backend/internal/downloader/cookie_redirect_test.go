package downloader

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quick-download/backend/internal/cookiefile"
)

// Cookies follow a download through redirects only where they belong: never
// to another site, and on the same site only where their path matches.
func TestCookiesDoNotFollowRedirectsElsewhere(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 64<<10)
	var mu sync.Mutex
	seen := map[string][]string{} // path -> Cookie headers received

	record := func(r *http.Request) {
		mu.Lock()
		seen[r.Host+r.URL.Path] = append(seen[r.Host+r.URL.Path], r.Header.Get("Cookie"))
		mu.Unlock()
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		http.ServeContent(w, r, "f.bin", time.Unix(1700000000, 0), bytes.NewReader(body))
	}))
	defer other.Close()
	// The CDN on "localhost" is a different host from the site on 127.0.0.1.
	cdn, _ := url.Parse(other.URL)
	cdn.Host = "localhost:" + cdn.Port()

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		switch r.URL.Path {
		case "/media/elsewhere":
			http.Redirect(w, r, cdn.String()+"/f.bin", http.StatusFound)
		case "/media/samesite":
			http.Redirect(w, r, "/files/f.bin", http.StatusFound)
		case "/files/f.bin":
			http.ServeContent(w, r, "f.bin", time.Unix(1700000000, 0), bytes.NewReader(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()
	host := strings.Split(strings.TrimPrefix(site.URL, "http://"), ":")[0]

	cookies := []cookiefile.Cookie{
		{Domain: host, HostOnly: true, Path: "/media", Name: "media_only", Value: "SECRET_MEDIA"},
		{Domain: host, HostOnly: true, Path: "/", Name: "site", Value: "SECRET_SITE"},
		{Domain: host, HostOnly: true, Path: "/", Name: "secure", Value: "SECRET_SECURE", Secure: true},
	}

	for _, start := range []string{"/media/elsewhere", "/media/samesite"} {
		snap := runJob(t, testConfig(t), Request{URL: site.URL + start, Cookies: cookies, Filename: "f.bin"})
		if snap.State != StateCompleted {
			t.Fatalf("%s: state %s: %s", start, snap.State, snap.Error)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for path, headers := range seen {
		for _, h := range headers {
			switch {
			case strings.HasPrefix(path, "localhost:"):
				if h != "" {
					t.Errorf("another site received cookies: %s -> %q", path, h)
				}
			case strings.HasSuffix(path, "/files/f.bin"):
				if strings.Contains(h, "SECRET_MEDIA") {
					t.Errorf("a /media cookie was sent to %s: %q", path, h)
				}
				if !strings.Contains(h, "SECRET_SITE") {
					t.Errorf("the site cookie is missing on %s: %q", path, h)
				}
			}
			if strings.Contains(h, "SECRET_SECURE") {
				t.Errorf("a Secure cookie went over plain http to %s", path)
			}
		}
	}
	if len(seen["localhost:"+cdn.Port()+"/f.bin"]) == 0 {
		t.Fatal("the redirect to the other site was never followed")
	}
}
