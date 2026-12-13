//go:build darwin || windows

package certs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

const firefoxRootPreference = "security.enterprise_roots.enabled"

type firefoxPolicies struct {
	Certificates struct {
		ImportEnterpriseRoots *bool
	}
	Preferences map[string]json.RawMessage
}

type firefoxRootPolicy struct {
	Value  *bool
	Status string
}

func (policy firefoxPolicies) enterpriseRoots() (firefoxRootPolicy, error) {
	if value := policy.Certificates.ImportEnterpriseRoots; value != nil {
		return firefoxRootPolicy{Value: value, Status: "locked"}, nil
	}
	raw := policy.Preferences[firefoxRootPreference]
	if raw == nil {
		return firefoxRootPolicy{}, nil
	}
	var enabled *bool
	if err := json.Unmarshal(raw, &enabled); err == nil {
		return firefoxRootPolicy{Value: enabled}, nil
	}
	var pref firefoxRootPolicy
	if err := json.Unmarshal(raw, &pref); err != nil {
		return firefoxRootPolicy{}, fmt.Errorf("read Firefox %s policy: %w", firefoxRootPreference, err)
	}
	return pref, nil
}

func readFirefoxPolicies(distribution string) (firefoxRootPolicy, error) {
	path := filepath.Join(distribution, "policies.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return firefoxRootPolicy{}, nil
	}
	if err != nil {
		return firefoxRootPolicy{}, err
	}
	var document struct {
		Policies firefoxPolicies
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return firefoxRootPolicy{}, fmt.Errorf("read %q: %w", path, err)
	}
	return document.Policies.enterpriseRoots()
}

func (i *trustInstaller) checkFirefoxRoots(dir string, policy firefoxRootPolicy, policyErr error) {
	if policyErr != nil {
		i.result("Firefox OS-root integration policy", "", policyErr)
		return
	}
	if policy.Status == "locked" && policy.Value != nil && !*policy.Value {
		i.result("Firefox OS-root integration", "", errors.New("disabled by Firefox policy"))
		return
	}
	profiles, err := firefoxProfiles(dir)
	if err != nil {
		i.result(fmt.Sprintf("Firefox profile registry %q", dir), "", err)
	} else if len(profiles) == 0 {
		i.result("Firefox", "no initialized profiles; launch Firefox and rerun", nil)
	}
	for _, profile := range profiles {
		store := fmt.Sprintf("Firefox OS-root integration for %q", profile)
		initialized, err := regularFile(filepath.Join(profile, "prefs.js"))
		switch {
		case err != nil:
			i.result(store, "", err)
		case !initialized:
			i.result(store, "uninitialized; launch the profile and rerun", nil)
		case policy.Status != "locked":
			enabled, err := firefoxRootPref(profile, policy)
			if err == nil && enabled != nil && !*enabled {
				err = fmt.Errorf("%s is disabled in this profile", firefoxRootPreference)
			}
			if err != nil {
				i.result(store, "", err)
			}
		}
	}
}

func firefoxRootPref(profile string, policy firefoxRootPolicy) (*bool, error) {
	if policy.Status == "clear" {
		return nil, nil
	}
	if policy.Status == "user" {
		return policy.Value, nil
	}
	line := regexp.MustCompile(`(?m)^\s*user_pref\s*\(\s*"security\.enterprise_roots\.enabled"\s*,\s*(true|false)\s*\)\s*;`)
	// user.js is reapplied at Firefox startup and overrides prefs.js.
	for _, name := range []string{"user.js", "prefs.js"} {
		data, err := os.ReadFile(filepath.Join(profile, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if matches := line.FindAllSubmatch(data, -1); len(matches) > 0 {
			enabled := string(matches[len(matches)-1][1]) == "true"
			return &enabled, nil
		}
	}
	return policy.Value, nil
}
