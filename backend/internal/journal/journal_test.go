package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quick-download/backend/internal/cookiefile"
	"github.com/quick-download/backend/internal/downloader"
)

func rec(id string, state downloader.State, created int64) downloader.JobRecord {
	return downloader.JobRecord{
		ID:        id,
		State:     state,
		CreatedAt: created,
		Request: downloader.Request{
			URL:     "https://example.com/" + id,
			Cookie:  "sessionid=SECRET",
			Cookies: []cookiefile.Cookie{{Domain: ".example.com", Name: "sessionid", Value: "SECRET"}},
		},
	}
}

func TestReplayResumesUnfinishedOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	j.Save(rec("a", downloader.StateDownloading, 1))
	j.Save(rec("b", downloader.StateCompleted, 2))
	j.Save(rec("c", downloader.StateQueued, 3))
	j.Save(rec("d", downloader.StateInterrupted, 4))
	j.Save(rec("e", downloader.StateQueued, 5))
	j.Forget("e")
	j.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	var ids []string
	for _, r := range again.Unfinished() {
		ids = append(ids, r.ID)
	}
	if got := strings.Join(ids, ","); got != "a,c,d" {
		t.Fatalf("unfinished = %s, want a,c,d", got)
	}
	if n := len(again.All()); n != 4 {
		t.Fatalf("all = %d jobs, want 4", n)
	}
}

func TestCookiesNeverReachDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	j.Save(rec("a", downloader.StateQueued, 1))
	j.Close()
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("credentials written to the journal:\n%s", raw)
	}
}

// A host killed mid-write leaves half a line; the journal must still open and
// keep everything written before it.
func TestTornFinalLineIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	j, _ := Open(path)
	j.Save(rec("a", downloader.StateDownloading, 1))
	j.Close()

	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"op":"put","job":{"id":"b","sta`)
	f.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatalf("torn journal did not open: %v", err)
	}
	defer again.Close()
	if u := again.Unfinished(); len(u) != 1 || u[0].ID != "a" {
		t.Fatalf("unfinished after torn line = %+v", u)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), `"sta`+"\n") || strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("journal not compacted:\n%s", raw)
	}
}
