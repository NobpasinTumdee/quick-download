package saveroots

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// shortName returns the 8.3 name of an existing path, skipping the test when
// the volume does not create short names.
func shortName(t *testing.T, long string) string {
	t.Helper()
	in, _ := syscall.UTF16PtrFromString(long)
	buf := make([]uint16, syscall.MAX_PATH)
	n, err := syscall.GetShortPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		t.Skipf("no short name for %s: %v", long, err)
	}
	short := syscall.UTF16ToString(buf[:n])
	if strings.EqualFold(short, long) {
		t.Skip("8.3 short names are turned off on this volume")
	}
	return short
}

// GitHub's runners approve %TEMP% roots as C:\Users\RUNNER~1\..., while a
// started job remembers its resolved, long folder. Resume must accept it.
func TestShortAndLongNamesAreTheSameRoot(t *testing.T) {
	base := t.TempDir()
	long := filepath.Join(base, "QuickDownloadLongFolderName")
	if err := os.MkdirAll(long, 0o755); err != nil {
		t.Fatal(err)
	}
	short := shortName(t, long)
	shortBase := shortName(t, base)
	real, err := filepath.EvalSymlinks(long)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, root, request string }{
		{"root short, request long", short, long},
		{"root long, request short", long, short},
		{"root short, request long subfolder", short, filepath.Join(long, "sub")},
		// GitHub's case: a new folder under a short-named parent, root all short.
		{"root short, request new folder under a short parent", short, filepath.Join(shortBase, "QuickDownloadLongFolderName", "new", "sub")},
		{"root long, request new folders under its short name", long, filepath.Join(short, "new1", "new2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Load(filepath.Join(t.TempDir(), "roots.json"), tc.root)
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Resolve(tc.request)
			if err != nil {
				t.Fatalf("Resolve(%s) with root %s: %v", tc.request, tc.root, err)
			}
			if !within(got, real) {
				t.Fatalf("resolved to %s, want inside %s", got, real)
			}
		})
	}

	// A short name does not open a way out: a sibling of the root stays refused.
	r, err := Load(filepath.Join(t.TempDir(), "roots.json"), short)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(filepath.Join(base, "elsewhere")); err == nil {
		t.Fatal("a folder next to the root was accepted")
	}
	if _, err := os.Stat(filepath.Join(base, "elsewhere")); !os.IsNotExist(err) {
		t.Fatal("the refused folder was created")
	}
}
