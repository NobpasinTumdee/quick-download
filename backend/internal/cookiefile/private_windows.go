package cookiefile

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	procSDDL = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
)

// writePrivate creates path with a protected DACL granting access to the
// current user only - no inherited entries, so not even Administrators or
// SYSTEM get the implicit read that %LOCALAPPDATA% would otherwise pass down.
// CREATE_NEW refuses to reuse an existing file, so the ACL is always ours.
func writePrivate(path string, data []byte) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	sddl, err := syscall.UTF16PtrFromString("D:P(A;;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	var sd uintptr
	if r, _, e := procSDDL.Call(uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&sd)), 0); r == 0 {
		return fmt.Errorf("security descriptor: %w", e)
	}
	defer syscall.LocalFree(syscall.Handle(sd))

	sa := &syscall.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(syscall.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_WRITE, 0, sa, syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fmt.Errorf("create cookie file: %w", err)
	}
	defer syscall.CloseHandle(h)

	for len(data) > 0 {
		var n uint32
		if err := syscall.WriteFile(h, data, &n, nil); err != nil {
			return fmt.Errorf("write cookie file: %w", err)
		}
		data = data[n:]
	}
	return nil
}

func currentUserSID() (string, error) {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer tok.Close()
	user, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String()
}
