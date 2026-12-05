// Package saveroots decides where downloads may be written.
//
// The user approves folders ("roots"); a download may land in a root or any
// folder below it, and nowhere else. The checks are made on the real,
// symlink-resolved path, so a junction planted inside an approved folder
// cannot redirect a file to, say, the Startup folder.
package saveroots

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrNotApproved is returned for a path outside every approved root.
var ErrNotApproved = errors.New("folder is not an approved download location")

// Roots is the persisted list of approved folders. It is safe for concurrent use.
type Roots struct {
	mu    sync.Mutex
	file  string   // JSON file the list is saved to ("" = memory only)
	def   string   // the default root, used for an empty request
	roots []string // cleaned absolute paths, default first
}

// Load reads the approved roots from file, creating it with only the default
// root when it does not exist yet.
func Load(file, defaultRoot string) (*Roots, error) {
	def, err := normalise(defaultRoot)
	if err != nil {
		return nil, fmt.Errorf("default download folder: %w", err)
	}
	r := &Roots{file: file, def: def}

	raw, err := os.ReadFile(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.roots = []string{def}
		return r, r.saveLocked()
	case err != nil:
		return nil, err
	}
	var stored struct {
		Roots []string `json:"roots"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("%s is corrupt: %w", file, err)
	}
	for _, s := range stored.Roots {
		if n, err := normalise(s); err == nil {
			r.roots = appendUnique(r.roots, n)
		}
	}
	if len(r.roots) == 0 {
		r.roots = []string{def}
	}
	return r, nil
}

// List returns the approved roots.
func (r *Roots) List() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.roots...)
}

// Default is the folder used when a download names none.
func (r *Roots) Default() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.roots) > 0 {
		return r.roots[0]
	}
	return r.def
}

// Add approves a folder. Only the user may do this (through the extension UI).
func (r *Roots) Add(dir string) error {
	n, err := normalise(dir)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roots = appendUnique(r.roots, n)
	return r.saveLocked()
}

// Remove withdraws approval. Removing the last root restores the default, so
// downloads always have somewhere to go.
func (r *Roots) Remove(dir string) error {
	n, err := normalise(dir)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.roots[:0]
	for _, existing := range r.roots {
		if !strings.EqualFold(existing, n) {
			kept = append(kept, existing)
		}
	}
	r.roots = kept
	if len(r.roots) == 0 {
		r.roots = []string{r.def}
	}
	return r.saveLocked()
}

// Contains reports whether dir, which must already exist, is inside an
// approved folder, both as written and where it really is (junctions and
// symlinks followed). Unlike Resolve it never creates anything; the
// uninstaller uses it before deleting partial downloads.
func (r *Roots) Contains(dir string) bool {
	dir, err := normalise(dir)
	if err != nil {
		return false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	return (r.covers(dir, true) || r.resolvedCovered(dir)) && r.covers(real, true)
}

// Resolve validates a requested download folder and returns it, created and
// fully resolved. An empty request means the default root.
func (r *Roots) Resolve(requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = r.Default()
	}
	dir, err := normalise(requested)
	if err != nil {
		return "", err
	}

	// Check the path before anything is created there. Roots count as written
	// and where they really are, and so does the request (its deepest existing
	// folder resolved, the rest appended), so a short 8.3 name
	// (C:\Users\RUNNER~1\...) and its long name are the same place: a job
	// remembered by its resolved path resumes in a root that was approved in
	// short form, and the other way round.
	if !r.covers(dir, true) && !r.resolvedCovered(dir) {
		return "", fmt.Errorf("%w: %s", ErrNotApproved, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("cannot create %s: %w", dir, err)
	}

	// Then check where it really is, now that it exists: a junction or symlink
	// anywhere along the path is followed here.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("cannot resolve %s: %w", dir, err)
	}
	if !r.covers(real, true) {
		return "", fmt.Errorf("%w: %s resolves to %s", ErrNotApproved, dir, real)
	}
	return real, nil
}

// covers reports whether path is an approved root or lies below one. With
// resolved set, the roots are compared by their symlink-resolved location too.
func (r *Roots) covers(path string, resolved bool) bool {
	for _, root := range r.List() {
		if within(path, root) {
			return true
		}
		if resolved {
			if real, ok := resolveDeepest(root); ok && within(path, real) {
				return true
			}
		}
	}
	return false
}

// resolvedCovered reports whether dir, resolved as far as it exists, is
// approved. Nothing is created for this check.
func (r *Roots) resolvedCovered(dir string) bool {
	real, ok := resolveDeepest(dir)
	return ok && r.covers(real, true)
}

// resolveDeepest resolves the deepest existing folder of a clean absolute path
// (symlinks, junctions and 8.3 short names) and appends the components that do
// not exist yet: C:\Users\RUNNER~1\new\sub -> C:\Users\runneradmin\new\sub.
func resolveDeepest(p string) (string, bool) {
	var missing []string
	for cur := filepath.Clean(p); ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				real = filepath.Join(real, missing[i])
			}
			return real, true
		}
		parent := filepath.Dir(cur)
		base := filepath.Base(cur)
		if parent == cur || base == ".." {
			return "", false
		}
		missing = append(missing, base)
		cur = parent
	}
}

// within reports whether path equals root or is below it, comparing whole
// path components case-insensitively (NTFS semantics), so C:\Downloads2 is not
// inside C:\Downloads.
func within(path, root string) bool {
	rel, err := filepath.Rel(strings.ToLower(root), strings.ToLower(path))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// normalise accepts only plain absolute drive or UNC paths. Device namespaces
// (\\?\, \\.\) and NTFS alternate data streams (a ':' after the drive) are
// refused outright: they are never what a user means by "a folder".
func normalise(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("empty folder path")
	}
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `//?/`) || strings.HasPrefix(p, `//./`) {
		return "", fmt.Errorf("device paths are not allowed: %s", p)
	}
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("folder must be an absolute path: %s", p)
	}
	if strings.Contains(clean[len(filepath.VolumeName(clean)):], ":") {
		return "", fmt.Errorf("invalid folder path: %s", p)
	}
	return clean, nil
}

func (r *Roots) saveLocked() error {
	if r.file == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(r.file), 0o755); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(struct {
		Roots []string `json:"roots"`
	}{r.roots}, "", "  ")
	tmp := r.file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, r.file)
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if strings.EqualFold(existing, v) {
			return list
		}
	}
	return append(list, v)
}
