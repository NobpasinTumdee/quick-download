package cookiefile

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// chromeSample is what chrome.cookies.getAll returns for an Instagram page,
// trimmed to the fields the extension forwards (values are fake). Note the
// shapes: domain cookies with a leading dot and hostOnly false, a host-only
// cookie without the dot, HttpOnly session cookies with no expirationDate.
const chromeSample = `[
 {"domain":".instagram.com","hostOnly":false,"path":"/","secure":true,"httpOnly":true,"name":"sessionid","value":"123%3Aabc%3A9%3AAYfake","expirationDate":1830000000.25},
 {"domain":".instagram.com","hostOnly":false,"path":"/","secure":true,"httpOnly":false,"name":"csrftoken","value":"fakecsrf","expirationDate":1830000000},
 {"domain":".instagram.com","hostOnly":false,"path":"/","secure":true,"httpOnly":false,"name":"ds_user_id","value":"123","expirationDate":1830000000},
 {"domain":".instagram.com","hostOnly":false,"path":"/","secure":true,"httpOnly":true,"name":"rur","value":"\"CLN\\054123\\0541800000000:01fake\""},
 {"domain":"www.instagram.com","hostOnly":true,"path":"/","secure":true,"httpOnly":false,"name":"wd","value":"1280x720"}
]`

func TestNetscapeFromChromeCookies(t *testing.T) {
	var cookies []Cookie
	if err := json.Unmarshal([]byte(chromeSample), &cookies); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	got := string(Netscape(cookies, now))
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")

	if lines[0] != "# Netscape HTTP Cookie File" {
		t.Fatalf("header %q: yt-dlp (http.cookiejar) refuses a file without it", lines[0])
	}
	want := []string{
		"#HttpOnly_.instagram.com\tTRUE\t/\tTRUE\t1830000000\tsessionid\t123%3Aabc%3A9%3AAYfake",
		".instagram.com\tTRUE\t/\tTRUE\t1830000000\tcsrftoken\tfakecsrf",
		".instagram.com\tTRUE\t/\tTRUE\t1830000000\tds_user_id\t123",
		// Session cookie: no expirationDate. Written with a 24 h expiry, not
		// 0, so no cookie loader can treat it as already expired.
		"#HttpOnly_.instagram.com\tTRUE\t/\tTRUE\t1800086400\trur\t\"CLN\\054123\\0541800000000:01fake\"",
		"www.instagram.com\tFALSE\t/\tTRUE\t1800086400\twd\t1280x720",
	}
	if len(lines)-1 != len(want) {
		t.Fatalf("got %d cookie lines, want %d:\n%s", len(lines)-1, len(want), got)
	}
	for i, w := range want {
		if lines[i+1] != w {
			t.Errorf("line %d:\n got %q\nwant %q", i+1, lines[i+1], w)
		}
		if n := strings.Count(lines[i+1], "\t"); n != 6 {
			t.Errorf("line %d has %d tabs, want exactly 6", i+1, n)
		}
	}
}

func TestSummaryNamesNoValues(t *testing.T) {
	var cookies []Cookie
	if err := json.Unmarshal([]byte(chromeSample), &cookies); err != nil {
		t.Fatal(err)
	}
	got := Summary(cookies)
	want := "5 for .instagram.com (csrftoken, ds_user_id, rur, sessionid); www.instagram.com (wd)"
	if got != want {
		t.Fatalf("summary\n got %q\nwant %q", got, want)
	}
	for _, c := range cookies {
		if strings.Contains(got, c.Value) {
			t.Fatalf("summary leaks the value of %s", c.Name)
		}
	}
	if Summary(nil) != "none" {
		t.Fatalf("empty summary %q", Summary(nil))
	}
}

// TestYtDlpSendsOurCookies runs the real yt-dlp against a file written by
// Write and checks, through a local proxy, which cookies it sends. It needs
// QD_YTDLP=<path to yt-dlp.exe>; without it the test is skipped.
//
// Secure cookies only travel over HTTPS, which a plain proxy cannot see, so
// the sample is replayed here as non-secure cookies on a test domain; one
// secure cookie checks that column 4 is read as the secure flag.
func TestYtDlpSendsOurCookies(t *testing.T) {
	ytdlp := os.Getenv("QD_YTDLP")
	if ytdlp == "" {
		t.Skip("set QD_YTDLP to a yt-dlp executable to run this check")
	}

	var mu sync.Mutex
	var seen []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+" "+r.Header.Get("Cookie"))
		mu.Unlock()
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "4")
		_, _ = w.Write([]byte("test"))
	}))
	defer proxy.Close()

	cookies := []Cookie{
		{Domain: ".qd-test.example", Path: "/", HTTPOnly: true, Name: "sessionid", Value: "s1", Expires: float64(time.Now().Add(time.Hour).Unix())},
		{Domain: ".qd-test.example", Path: "/", Name: "csrftoken", Value: "c1", Expires: float64(time.Now().Add(time.Hour).Unix())},
		{Domain: ".qd-test.example", Path: "/", HTTPOnly: true, Name: "session_only", Value: "x"}, // no expiry
		{Domain: "www.qd-test.example", HostOnly: true, Path: "/", Name: "hostonly", Value: "h"},
		{Domain: "other.qd-test.example", HostOnly: true, Path: "/", Name: "elsewhere", Value: "no"},
		{Domain: ".qd-test.example", Path: "/", Secure: true, Name: "secureonly", Value: "no"},
	}
	dir := t.TempDir()
	path, cleanup, err := Write(dir, cookies)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	cmd := exec.Command(ytdlp, "--ignore-config", "--no-warnings", "--simulate",
		"--proxy", proxy.URL, "--cookies", path, "--",
		"http://www.qd-test.example/clip.mp4")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("yt-dlp: %v\n%s", err, out)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Errorf("cookies.txt gone before cleanup: %v", statErr)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatalf("yt-dlp made no request through the proxy:\n%s", out)
	}
	host, header, _ := strings.Cut(seen[0], " ")
	if host != "www.qd-test.example" {
		t.Fatalf("request went to %q", host)
	}
	var names []string
	for _, part := range strings.Split(header, ";") {
		if name, _, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	want := []string{"csrftoken", "hostonly", "session_only", "sessionid"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("yt-dlp sent %v, want %v (Cookie: %q)\nfile:\n%s", names, want, header, mustRead(t, path))
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return err.Error()
	}
	return string(b)
}
