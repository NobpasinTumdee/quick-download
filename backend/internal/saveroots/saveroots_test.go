package saveroots

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func newRoots(t *testing.T) (*Roots, string) {
	t.Helper()
	base := t.TempDir()
	def := filepath.Join(base, "Downloads", "QuickDownload")
	r, err := Load(filepath.Join(base, "state", "roots.json"), def)
	if err != nil {
		t.Fatal(err)
	}
	return r, base
}

func TestDefaultRootIsApprovedAndCreated(t *testing.T) {
	r, base := newRoots(t)
	got, err := r.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(filepath.Base(got), "QuickDownload") {
		t.Fatalf("default resolved to %s", got)
	}
	if st, err := os.Stat(got); err != nil || !st.IsDir() {
		t.Fatalf("default folder not created: %v", err)
	}
	sub, err := r.Resolve(filepath.Join(base, "Downloads", "QuickDownload", "Music", "Live"))
	if err != nil {
		t.Fatalf("a subfolder of an approved root must be allowed: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(sub), strings.ToLower(filepath.Join("Music", "Live"))) {
		t.Fatalf("subfolder resolved to %s", sub)
	}
}

func TestRejectsAnythingOutsideApprovedRoots(t *testing.T) {
	r, base := newRoots(t)
	appdata, _ := os.UserConfigDir()
	startup := filepath.Join(appdata, `Microsoft\Windows\Start Menu\Programs\Startup`)
	for _, p := range []string{
		startup,
		filepath.Join(base, "Downloads"), // the parent of the root
		filepath.Join(base, "Downloads", "QuickDownload2"),      // prefix, not a child
		filepath.Join(base, "Downloads", "QuickDownload", ".."), // climbs out
		`relative\folder`,
		`\\?\C:\Windows`,
		`\\.\PhysicalDrive0`,
		filepath.Join(base, "Downloads", "QuickDownload") + `:hidden`,
	} {
		if _, err := r.Resolve(p); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "Downloads", "QuickDownload2")); !os.IsNotExist(err) {
		t.Error("a refused folder was created anyway")
	}
}

// A junction inside an approved folder must not become a way out of it.
func TestJunctionCannotEscape(t *testing.T) {
	r, base := newRoots(t)
	root, err := r.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction here: %v %s", err, out)
	}
	if _, err := r.Resolve(filepath.Join(link, "sub")); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("junction escape not refused: %v", err)
	}
}

func TestAddRemovePersist(t *testing.T) {
	r, base := newRoots(t)
	media := filepath.Join(base, "Media")
	if _, err := r.Resolve(media); err == nil {
		t.Fatal("unapproved folder accepted before Add")
	}
	if err := r.Add(media); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(filepath.Join(media, "Clips")); err != nil {
		t.Fatalf("approved folder refused: %v", err)
	}

	reloaded, err := Load(filepath.Join(base, "state", "roots.json"), filepath.Join(base, "ignored"))
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.List(); len(got) != 2 || !strings.EqualFold(got[1], media) {
		t.Fatalf("roots not persisted: %v", got)
	}

	if err := reloaded.Remove(strings.ToUpper(media)); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Resolve(media); err == nil {
		t.Fatal("removed folder still accepted")
	}
	// Removing the last root falls back to the default rather than to nothing.
	if err := reloaded.Remove(reloaded.Default()); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.List()) != 1 {
		t.Fatalf("expected the default root back, got %v", reloaded.List())
	}
}
