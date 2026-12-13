package certs

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// firefoxProfiles reads the profile registry without launching Firefox or creating a profile.
func firefoxProfiles(dir string) ([]string, error) {
	file, err := os.Open(filepath.Join(dir, "profiles.ini"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var profiles []string
	var profileErrors error
	seen := make(map[string]bool)
	addProfile := func(section, relative, path string) error {
		if !strings.HasPrefix(section, "Profile") {
			return nil
		}
		switch {
		case path != "" && relative == "1" && !filepath.IsAbs(path):
			path = filepath.Join(dir, path)
		case relative == "0" && filepath.IsAbs(path):
			path = filepath.Clean(path)
		default:
			return fmt.Errorf("invalid Firefox profile path in %s, section %q", file.Name(), section)
		}
		if !seen[path] {
			profiles = append(profiles, path)
			seen[path] = true
		}
		return nil
	}

	var section, relative, path string
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(lines.Text(), "\uFEFF"))
		if header, ok := strings.CutPrefix(line, "["); ok && strings.HasSuffix(header, "]") {
			if err := addProfile(section, relative, path); err != nil {
				profileErrors = errors.Join(profileErrors, err)
			}
			section, relative, path = strings.TrimSuffix(header, "]"), "", ""
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		switch strings.TrimSpace(key) {
		case "Path":
			path = strings.TrimSpace(value)
		case "IsRelative":
			relative = strings.TrimSpace(value)
		}
	}
	if err := lines.Err(); err != nil {
		return profiles, errors.Join(profileErrors, fmt.Errorf("read %s: %w", file.Name(), err))
	}
	profileErrors = errors.Join(profileErrors, addProfile(section, relative, path))
	return profiles, profileErrors
}
