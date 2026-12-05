package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quick-download/backend/internal/downloader"
)

// Only the Quick Download extension may start a session: anything else gets a
// fatal event and nothing runs.
func TestHostRefusesOtherCallers(t *testing.T) {
	setup(t)
	saved := expectedOrigin
	expectedOrigin = "chrome-extension://kkdneijeaicbncecdhfjolkodalniecl/"
	defer func() { expectedOrigin = saved }()

	for _, args := range [][]string{
		{"chrome-extension://someoneelse/"},
		{"chrome-extension://kkdneijeaicbncecdhfjolkodalniecl.evil/"},
		{},
	} {
		var out bytes.Buffer
		if code := run(strings.NewReader(""), &out, args); code == 0 {
			t.Errorf("caller %v was served", args)
		}
		if !strings.Contains(out.String(), `"fatal"`) {
			t.Errorf("caller %v: no fatal event: %q", args, out.String())
		}
	}
}

// Garbage frames get an error reply and the session goes on; an oversized
// length header ends the session without reading (allocating) the payload.
func TestHostSurvivesMalformedFrames(t *testing.T) {
	setup(t)
	c := startHost(t)
	frame := func(payload []byte) {
		var h [4]byte
		binary.LittleEndian.PutUint32(h[:], uint32(len(payload)))
		if _, err := c.in.Write(append(h[:], payload...)); err != nil {
			t.Fatal(err)
		}
	}
	// Replies to unparseable messages carry no id.
	ch := make(chan map[string]any, 8)
	c.mu.Lock()
	c.reply["<nil>"] = ch
	c.mu.Unlock()
	for _, bad := range []string{"{not json", "[1,2,3]", `"just a string"`, "\x00\xff\xfe", "{}"} {
		frame([]byte(bad))
		select {
		case r := <-ch:
			if r["ok"] == true {
				t.Fatalf("%q accepted", bad)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no reply to %q", bad)
		}
	}
	c.mustOK("hello", nil) // still serving

	var h [4]byte
	binary.LittleEndian.PutUint32(h[:], 1<<30) // 1 GiB, never sent
	if _, err := c.in.Write(h[:]); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.exit:
	case <-time.After(20 * time.Second):
		t.Fatal("host kept running after an oversized frame")
	}
}

// A cookie value is used for the request and nowhere else: not in the journal,
// the log, the private folder or anything sent to the extension. Signed URL
// tokens stay out of the log.
func TestCookieValuesNeverLeaveTheProcess(t *testing.T) {
	home, _ := setup(t)
	const secret = "QDSECRET-c00kie-value"
	const token = "QDTOKEN-signed-query"
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Cookie")
		w.Header().Set("Content-Length", "5")
		_, _ = w.Write([]byte("hello"))
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)

	c := startHost(t)
	c.mustOK("hello", nil)
	data := c.mustOK("enqueue", map[string]any{
		"request": map[string]any{"url": ts.URL + "/v.mp4?oe=" + token + "&sig=" + token, "filename": "v.mp4",
			"cookies": []map[string]any{{"domain": u.Hostname(), "hostOnly": true, "path": "/", "name": "sessionid", "value": secret}}},
	})
	id := fmt.Sprint(data["jobId"])
	c.waitJob(id, func(j downloader.JobSnapshot) bool { return j.State == downloader.StateCompleted })
	c.mustOK("list", nil)
	c.closePort()

	if got != "sessionid="+secret {
		t.Fatalf("the site did not get its cookie: %q", got)
	}
	c.mu.Lock()
	sent := bytes.Join(c.raw, []byte("\n"))
	c.mu.Unlock()
	if bytes.Contains(sent, []byte(secret)) {
		t.Error("a cookie value was sent to the extension")
	}
	journal, _ := os.ReadFile(filepath.Join(home, "jobs.jsonl"))
	if len(journal) == 0 || bytes.Contains(journal, []byte(secret)) {
		t.Errorf("journal empty or holds the cookie (%d bytes)", len(journal))
	}
	logText, _ := os.ReadFile(filepath.Join(home, "logs", "host.log"))
	if len(logText) == 0 {
		t.Fatal("no log written")
	}
	for _, s := range []string{secret, token} {
		if bytes.Contains(logText, []byte(s)) {
			t.Errorf("%s is in host.log", s)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(home, "private")); len(entries) != 0 {
		t.Errorf("files left in private: %v", entries)
	}
}
