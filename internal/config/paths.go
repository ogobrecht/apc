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

func (p *Project) validateResources() error {
	apcDir := filepath.Join(p.Directory, projectstate.DirectoryName)
	paths := []resourcePath{
		{selectedConfigField, p.Path},
		{configName, filepath.Join(p.Directory, configName)},
		{projectstate.DirectoryName + "/" + exportName, filepath.Join(apcDir, exportName)},
		{projectstate.DirectoryName + "/" + projectstate.LockFilename, filepath.Join(apcDir, projectstate.LockFilename)},
		{projectstate.DirectoryName + "/" + projectstate.StateFilename, filepath.Join(apcDir, projectstate.StateFilename)},
		{projectstate.DirectoryName, apcDir},
		{"root CA certificate", filepath.Join(p.Directory, "certificates", "root-ca.crt")},
		{"root CA key", filepath.Join(p.Directory, "certificates", "root-ca.key")},
	}
	for _, name := range sortedKeys(p.Downloads) {
		download := p.Downloads[name]
		field := childPath("downloads", name)
		source, err := ResolveDownloadSource(p.Directory, download.Source)
		if err != nil {
			return fmt.Errorf("%s.source: %w", field, err)
		}
		download.Source = source
		target, err := managedPath(p.Directory, download.Target, field+".target", &paths)
		if err != nil {
			return err
		}
		download.Target = target
		if download.ExtractTo != nil {
			path, err := managedPath(p.Directory, *download.ExtractTo, field+".extract_to", &paths)
			if err != nil {
				return err
			}
			download.ExtractTo = &path
		}
		p.Downloads[name] = download
	}
	for _, name := range sortedKeys(p.Certificates) {
		cert := p.Certificates[name]
		field := childPath("certificates", name)
		if _, exists := p.Services[name]; !exists {
			return fmt.Errorf("%s: must reference a configured service", field)
		}
		if cert.KeyAlgorithm != nil && *cert.KeyAlgorithm != "ecdsa" && *cert.KeyAlgorithm != CertificateKeyRSA {
			return fmt.Errorf("%s.key_algorithm: expected ecdsa or rsa", field)
		}
		for i, san := range cert.SAN {
			if !validSAN(san) {
				return fmt.Errorf("%s.san[%d]: expected a DNS hostname or bare IP address", field, i)
			}
		}
		var err error
		cert.CertPath, err = certificatePath(p.Directory, cert.CertPath, name, ".crt", field+".cert_path", &paths)
		if err != nil {
			return err
		}
		cert.KeyPath, err = certificatePath(p.Directory, cert.KeyPath, name, ".key", field+".key_path", &paths)
		if err != nil {
			return err
		}
		p.Certificates[name] = cert
	}
	return checkOverlaps(paths)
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

func checkOverlaps(paths []resourcePath) error {
	resolved := make([]resolvedResource, 0, len(paths))
	for _, resource := range paths {
		canonical, err := resolveResource(resource.path, 0)
		if err != nil {
			return fmt.Errorf("%s: could not resolve resource path: %w", resource.field, pathCause(err))
		}
		info, err := os.Stat(canonical)
		if err != nil && !pathUnavailable(err) {
			return fmt.Errorf("%s: could not inspect resource path: %w", resource.field, pathCause(err))
		}
		current := resolvedResource{resource, canonical, info}
		for _, other := range resolved {
			// The selected configuration and the default name may refer to the same file.
			if resource.field == configName && other.field == selectedConfigField {
				continue
			}
			// Compare the individual APC files for hard links and the
			// directory for containment. They intentionally share a tree.
			if resource.field == projectstate.DirectoryName && filepath.Dir(other.path) == resource.path {
				continue
			}
			if pathsOverlap(current, other) {
				return fmt.Errorf("%s: path overlaps %s", current.field, other.field)
			}
		}
		resolved = append(resolved, current)
	}
	return nil
}

func pathsOverlap(a, b resolvedResource) bool {
	if a.info != nil && b.info != nil && os.SameFile(a.info, b.info) {
		return true
	}
	for _, left := range []string{a.path, a.canonical} {
		for _, right := range []string{b.path, b.canonical} {
			if containsPath(left, right) || containsPath(right, left) {
				return true
			}
		}
	}
	return false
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
