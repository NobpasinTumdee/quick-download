package updater

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall`

// SetInstalledVersion keeps "Apps & Features" in step with a self-update: the
// installer wrote DisplayVersion once, and a host update would otherwise leave
// it at the installed version forever. Only the per-user entry whose
// InstallLocation is this installation (app) is changed; returns whether one
// was found.
func SetInstalledVersion(app, version string) bool {
	root, err := registry.OpenKey(registry.CURRENT_USER, uninstallKey, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return false
	}
	defer root.Close()
	names, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return false
	}
	want := strings.ToLower(filepath.Clean(app))
	for _, name := range names {
		k, err := registry.OpenKey(root, name, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			continue
		}
		loc, _, errLoc := k.GetStringValue("InstallLocation")
		disp, _, _ := k.GetStringValue("DisplayName")
		if errLoc == nil && loc != "" && strings.ToLower(filepath.Clean(loc)) == want && strings.HasPrefix(disp, "Quick Download") {
			err = k.SetStringValue("DisplayVersion", version)
			k.Close()
			return err == nil
		}
		k.Close()
	}
	return false
}
