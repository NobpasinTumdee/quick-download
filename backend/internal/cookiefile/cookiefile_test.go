package cookiefile

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestNetscapeFormat(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	got := string(Netscape([]Cookie{
		{Domain: ".instagram.com", Path: "/", Secure: true, Name: "sessionid", Value: "abc", Expires: 1_900_000_000.5},
		{Domain: "www.example.com", HostOnly: true, Path: "", Name: "sid", Value: "v"},
		{Domain: "example.com", Path: "/x", Name: "domainwide", Value: "1", Expires: 1_850_000_000},
	}, now))

	want := "# Netscape HTTP Cookie File\n" +
		".instagram.com\tTRUE\t/\tTRUE\t1900000000\tsessionid\tabc\n" +
		"www.example.com\tFALSE\t/\tFALSE\t1800086400\tsid\tv\n" +
		".example.com\tTRUE\t/x\tFALSE\t1850000000\tdomainwide\t1\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A cookie value with a newline would inject a second, attacker-chosen cookie
// line; it must be dropped, not written.
func TestNetscapeSkipsInjection(t *testing.T) {
	got := string(Netscape([]Cookie{
		{Domain: ".a.com", Name: "x", Value: "1\n.evil.com\tTRUE\t/\tFALSE\t0\tsteal\tme"},
		{Domain: ".a.com\t", Name: "y", Value: "1"},
		{Domain: "", Name: "z", Value: "1"},
		{Domain: ".a.com", Name: "ok", Value: "1"},
	}, time.Unix(0, 0)))
	if strings.Contains(got, "evil") || strings.Count(got, "\n") != 2 {
		t.Fatalf("unsafe cookie written:\n%s", got)
	}
}

func TestHeaderForMatchesLikeABrowser(t *testing.T) {
	jar := []Cookie{
		{Domain: ".instagram.com", Name: "sessionid", Value: "s", Secure: true},
		{Domain: "www.instagram.com", HostOnly: true, Name: "hostonly", Value: "h"},
		{Domain: ".instagram.com", Path: "/api", Name: "api", Value: "a"},
		{Domain: ".evil.com", Name: "other", Value: "x"},
		{Domain: ".instagram.com", Name: "bad", Value: "1; injected=1"},
	}
	cases := map[string]string{
		"https://www.instagram.com/p/xyz/":    "sessionid=s; hostonly=h",
		"https://i.instagram.com/api/v1/feed": "sessionid=s; api=a",
		"https://i.instagram.com/apiary":      "sessionid=s",
		"http://www.instagram.com/":           "hostonly=h",
		"https://notinstagram.com/":           "",
		"https://scontent.cdninstagram.com/x": "",
	}
	for u, want := range cases {
		if got := HeaderFor(u, jar); got != want {
			t.Errorf("%s: got %q, want %q", u, got, want)
		}
	}
}

func TestWriteIsPrivateAndCleanupDeletes(t *testing.T) {
	dir := t.TempDir()
	path, cleanup, err := Write(dir, []Cookie{{Domain: ".a.com", Name: "n", Value: "v"}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "\tn\tv\n") {
		t.Fatalf("content %q, err %v", data, err)
	}

	sid, _ := currentUserSID()
	// Round-trip the expected DACL through Windows so a well-known account is
	// spelled the same way (the built-in Administrator, RID 500, prints as
	// "LA", as on GitHub's runners).
	if dacl, want := fileDACL(t, path), canonicalSDDL(t, "D:P(A;;FA;;;"+sid+")"); dacl != want {
		t.Fatalf("DACL = %q, want owner-only protected DACL %q for %s", dacl, want, sid)
	}

	cleanup()
	cleanup() // idempotent
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cookie file survived cleanup: %v", err)
	}
}

func TestSweepRemovesOnlyCookieFiles(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"cookies-a.txt", "cookies-b.txt", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := Sweep(dir); n != 2 {
		t.Fatalf("swept %d files, want 2", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal("unrelated file was removed")
	}
}

// fileDACL returns the DACL of path in SDDL form.
// canonicalSDDL returns how Windows itself writes the DACL of an SDDL string.
func canonicalSDDL(t *testing.T, sddl string) string {
	t.Helper()
	advapi := syscall.NewLazyDLL("advapi32.dll")
	fromString := advapi.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	toString := advapi.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
	const daclInfo = 4
	in, _ := syscall.UTF16PtrFromString(sddl)
	var sd uintptr
	if r, _, e := fromString.Call(uintptr(unsafe.Pointer(in)), 1, uintptr(unsafe.Pointer(&sd)), 0); r == 0 {
		t.Fatalf("parse %q: %v", sddl, e)
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	var str *uint16
	if r, _, e := toString.Call(sd, 1, daclInfo, uintptr(unsafe.Pointer(&str)), 0); r == 0 {
		t.Fatalf("format %q: %v", sddl, e)
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(str))))
	return syscall.UTF16ToString((*[1 << 16]uint16)(unsafe.Pointer(str))[:])
}

func fileDACL(t *testing.T, path string) string {
	t.Helper()
	advapi := syscall.NewLazyDLL("advapi32.dll")
	getInfo := advapi.NewProc("GetNamedSecurityInfoW")
	toString := advapi.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")

	const seFileObject, daclInfo = 1, 4
	p, _ := syscall.UTF16PtrFromString(path)
	var sd uintptr
	if r, _, _ := getInfo.Call(uintptr(unsafe.Pointer(p)), seFileObject, daclInfo, 0, 0, 0, 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		t.Fatalf("GetNamedSecurityInfo failed: %d", r)
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	var str *uint16
	if r, _, e := toString.Call(sd, 1, daclInfo, uintptr(unsafe.Pointer(&str)), 0); r == 0 {
		t.Fatalf("to SDDL: %v", e)
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(str))))
	return syscall.UTF16ToString((*[1 << 16]uint16)(unsafe.Pointer(str))[:])
}
