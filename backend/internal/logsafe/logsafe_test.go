package logsafe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedactKeepsWhatWasFetchedButNoTokens(t *testing.T) {
	cases := []struct{ in, want string }{
		{"GET https://scontent.cdninstagram.com/v/t51/123_n.mp4?oe=6789ABCD&oh=00_SECRET&_nc_ht=x -> 403",
			"GET https://scontent.cdninstagram.com/v/t51/123_n.mp4?… -> 403"},
		{"https://rr3---sn.googlevideo.com/videoplayback?expire=1&sig=SECRET&lsig=SECRET",
			"https://rr3---sn.googlevideo.com/videoplayback?…"},
		{`url="https://cdn.example/a/b.m3u8#frag" next`, `url="https://cdn.example/a/b.m3u8?…" next`},
		{"https://user:pass@host.example/x", "https://…@host.example/x"},
		// a signed path segment
		{"https://cdn.example/hls/ey0J9hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9abc123/seg1.ts",
			"https://cdn.example/hls/…/seg1.ts"},
		// ordinary long words and file paths stay
		{`saved C:\Users\me\Downloads\My clip [abc123].mp4`, `saved C:\Users\me\Downloads\My clip [abc123].mp4`},
		{"https://example.com/watch/very-long-but-ordinary-slug-without-digits-at-all",
			"https://example.com/watch/very-long-but-ordinary-slug-without-digits-at-all"},
	}
	for _, c := range cases {
		if got := Redact(c.in); got != c.want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestRedactHeadersAndLooseParameters(t *testing.T) {
	in := "--add-header Cookie: sessionid=SECRET1; csrftoken=SECRET2 | Authorization: Bearer SECRET3 | sig=SECRET4 token=SECRET5"
	got := Redact(in)
	for _, s := range []string{"SECRET1", "SECRET2", "SECRET3", "SECRET4", "SECRET5"} {
		if strings.Contains(got, s) {
			t.Fatalf("%s leaked: %s", s, got)
		}
	}
	if !strings.Contains(got, "Cookie: <redacted>") {
		t.Fatalf("header not marked: %s", got)
	}
	if got := Redact("Authorization: Bearer SECRET"); got != "Authorization: <redacted>" {
		t.Fatalf("authorization: %s", got)
	}
}

func TestWriterRedactsAndRotates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "host.log")
	w, err := Open(path, 200)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := w.Write([]byte("fetch https://x.example/f.mp4?token=SECRET done\n")); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	if len(cur) > 200 || len(old) > 200 || len(old) == 0 {
		t.Fatalf("sizes: current %d, previous %d", len(cur), len(old))
	}
	if strings.Contains(string(cur)+string(old), "SECRET") {
		t.Fatal("token written to the log")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("want host.log and host.log.1, got %d files", len(entries))
	}
}

func TestScrubFileCleansOldLogsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.log")
	old := "job 1: GET https://cdn.example/v.mp4?oe=SECRET&oh=SECRET2 -> 200\nplain line C:\\x\\y.mp4\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ScrubFile(path); err != nil {
		t.Fatal(err)
	}
	once, _ := os.ReadFile(path)
	if strings.Contains(string(once), "SECRET") || !strings.Contains(string(once), `plain line C:\x\y.mp4`) {
		t.Fatalf("scrubbed: %q", once)
	}
	if err := ScrubFile(path); err != nil {
		t.Fatal(err)
	}
	twice, _ := os.ReadFile(path)
	if string(twice) != string(once) {
		t.Fatalf("not idempotent:\n%q\n%q", once, twice)
	}
	if err := ScrubFile(filepath.Join(t.TempDir(), "missing.log")); err != nil {
		t.Fatal(err)
	}
}
