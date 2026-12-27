package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ogobrecht/apc/internal/projectstate"
)

type resourcePath struct {
	field string
	path  string
}

const selectedConfigField = "selected configuration"

func (p *Project) resolveResources() ([]resourcePath, error) {
	paths := []resourcePath{
		{selectedConfigField, p.Path},
		{configName, filepath.Join(p.Directory, configName)},
		{"root CA certificate", filepath.Join(p.Directory, "certificates", "root-ca.crt")},
		{"root CA key", filepath.Join(p.Directory, "certificates", "root-ca.key")},
	}
	for _, name := range sortedKeys(p.Downloads) {
		download := p.Downloads[name]
		field := childPath("downloads", name)
		source, err := ResolveDownloadSource(p.Directory, download.Source)
		if err != nil {
			return nil, fmt.Errorf("%s.source: %w", field, err)
		}
		download.Source = source
		target, err := managedPath(p.Directory, download.Target, field+".target", &paths)
		if err != nil {
			return nil, err
		}
		download.Target = target
		if download.ExtractTo != nil {
			path, err := managedPath(p.Directory, *download.ExtractTo, field+".extract_to", &paths)
			if err != nil {
				return nil, err
			}
			download.ExtractTo = &path
		}
		p.Downloads[name] = download
	}
	for _, name := range sortedKeys(p.Certificates) {
		cert := p.Certificates[name]
		field := childPath("certificates", name)
		if _, exists := p.Services[name]; !exists {
			return nil, fmt.Errorf("%s: must reference a configured service", field)
		}
		algorithm := cert.EffectiveKeyAlgorithm()
		if algorithm != CertificateKeyECDSA && algorithm != CertificateKeyRSA {
			return nil, fmt.Errorf("%s.key_algorithm: expected ecdsa or rsa", field)
		}
		for i, san := range cert.SAN {
			if !validSAN(san) {
				return nil, fmt.Errorf("%s.san[%d]: expected a DNS hostname or bare IP address", field, i)
			}
		}
		var err error
		cert.CertPath, err = certificatePath(p.Directory, cert.CertPath, name, ".crt", field+".cert_path", &paths)
		if err != nil {
			return nil, err
		}
		cert.KeyPath, err = certificatePath(p.Directory, cert.KeyPath, name, ".key", field+".key_path", &paths)
		if err != nil {
			return nil, err
		}
		p.Certificates[name] = cert
	}
	return paths, nil
}

func certificatePath(dir string, configured *string, name, extension, field string, paths *[]resourcePath) (*string, error) {
	value := filepath.Join("certificates", "leaf-"+name+extension)
	if configured != nil {
		value = *configured
	}
	resolved, err := managedPath(dir, value, field, paths)
	return &resolved, err
}

func managedPath(dir, value, field string, paths *[]resourcePath) (string, error) {
	if value == "" || strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("%s: expected a nonempty filesystem path", field)
	}
	full := absolutePath(dir, value)
	*paths = append(*paths, resourcePath{field, full})
	return full, nil
}

func absolutePath(dir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(dir, path)
}

type resolvedResource struct {
	resourcePath
	canonical string
	info      os.FileInfo
}

func checkOverlaps(paths []resourcePath, apcDir string) error {
	managed, err := inspectResource(resourcePath{projectstate.DirectoryName, apcDir})
	if err != nil {
		return err
	}
	// Check file identity for the known APC files. Check containment in
	// the managed directory separately, for project resources only.
	reserved := make([]resolvedResource, 0, 3)
	for _, name := range []string{exportName, projectstate.LockFilename, projectstate.StateFilename} {
		file, err := inspectResource(resourcePath{projectstate.DirectoryName + "/" + name, filepath.Join(apcDir, name)})
		if err != nil {
			return err
		}
		if err := checkResourceOverlaps(file, reserved, containsManagedPath); err != nil {
			return err
		}
		reserved = append(reserved, file)
	}
	resolved := make([]resolvedResource, 0, len(paths))
	for _, resource := range paths {
		current, err := inspectResource(resource)
		if err != nil {
			return err
		}
		if err := checkResourceOverlaps(current, reserved, containsManagedPath); err != nil {
			return err
		}
		if err := checkResourceOverlaps(current, resolved, containsPath); err != nil {
			return err
		}
		overlaps, err := overlapsDirectory(current, managed)
		if err != nil {
			return fmt.Errorf("%s: could not inspect resource ancestors: %w", current.field, pathCause(err))
		}
		if overlaps {
			return fmt.Errorf("%s: path overlaps %s", current.field, managed.field)
		}
		resolved = append(resolved, current)
	}
	return nil
}

func checkResourceOverlaps(current resolvedResource, prior []resolvedResource, contains func(string, string) bool) error {
	for _, other := range prior {
		// The selected configuration and the default name may refer to the same file.
		if current.field == configName && other.field == selectedConfigField {
			continue
		}
		if pathsOverlap(current, other, contains) {
			return fmt.Errorf("%s: path overlaps %s", current.field, other.field)
		}
	}
	return nil
}

func inspectResource(resource resourcePath) (resolvedResource, error) {
	canonical, err := resolveResource(resource.path, 0)
	if err != nil {
		return resolvedResource{}, fmt.Errorf("%s: could not resolve resource path: %w", resource.field, pathCause(err))
	}
	info, err := os.Stat(canonical)
	if err != nil && !pathUnavailable(err) {
		return resolvedResource{}, fmt.Errorf("%s: could not inspect resource path: %w", resource.field, pathCause(err))
	}
	return resolvedResource{resource, canonical, info}, nil
}

func overlapsDirectory(resource, directory resolvedResource) (bool, error) {
	if pathsOverlap(resource, directory, containsManagedPath) {
		return true, nil
	}
	inside, err := resource.hasDirectoryAncestor(directory.info)
	if inside || err != nil {
		return inside, err
	}
	return directory.hasDirectoryAncestor(resource.info)
}

func (r resolvedResource) hasDirectoryAncestor(directory os.FileInfo) (bool, error) {
	if directory == nil || !directory.IsDir() {
		return false, nil
	}
	found, err := hasDirectoryAncestor(r.path, directory)
	if found || err != nil || r.path == r.canonical {
		return found, err
	}
	return hasDirectoryAncestor(r.canonical, directory)
}

// hasDirectoryAncestor compares directory identities even if the leaf
// does not exist or filepath.Rel treats two spellings as different.
func hasDirectoryAncestor(path string, directory os.FileInfo) (bool, error) {
	for parent := filepath.Dir(path); parent != path; parent = filepath.Dir(path) {
		info, err := os.Stat(parent)
		if err != nil && !pathUnavailable(err) {
			return false, err
		}
		if err == nil && os.SameFile(info, directory) {
			return true, nil
		}
		path = parent
	}
	return false, nil
}

func pathsOverlap(a, b resolvedResource, contains func(string, string) bool) bool {
	if a.info != nil && b.info != nil && os.SameFile(a.info, b.info) {
		return true
	}
	for _, left := range []string{a.path, a.canonical} {
		for _, right := range []string{b.path, b.canonical} {
			if contains(left, right) || contains(right, left) {
				return true
			}
		}
	}
	return false
}

// For the APC reservation, filesystem identity handles case aliases. In
// particular, filepath.Rel folds Windows path components even in directories
// where the filesystem treats differently cased entries as distinct.
func containsManagedPath(dir, path string) bool {
	dirVolume, pathVolume := filepath.VolumeName(dir), filepath.VolumeName(path)
	if !strings.EqualFold(dirVolume, pathVolume) {
		return false
	}
	dir, path = dir[len(dirVolume):], path[len(pathVolume):]
	separator := string(filepath.Separator)
	return dir == path || strings.HasPrefix(path, strings.TrimSuffix(dir, separator)+separator)
}

func containsPath(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveResource resolves existing prefixes as well as symlinks to paths
// that have yet to be created, so absent managed outputs can still collide.
func resolveResource(path string, links int) (string, error) {
	if links >= 255 {
		return "", errors.New("too many symbolic links")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err == nil {
		return canonical, nil
	}
	if !pathUnavailable(err) {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil && !pathUnavailable(err) {
		return "", err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		return resolveResource(absolutePath(filepath.Dir(path), target), links+1)
	}

	parent := filepath.Dir(path)
	if parent == path {
		return path, nil
	}
	canonical, err = resolveResource(parent, links)
	if err != nil {
		return "", err
	}
	return filepath.Join(canonical, filepath.Base(path)), nil
}

func pathCause(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

func pathUnavailable(err error) bool {
	// Validation compares paths. The resource workflow checks whether
	// an existing parent can be used as a directory.
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
