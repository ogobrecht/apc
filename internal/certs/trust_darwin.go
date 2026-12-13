package certs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (i *trustInstaller) install() {
	const security = "/usr/bin/security"
	output, err := i.run(security, "login-keychain", "-d", "user")
	keychain := strings.Trim(strings.TrimSpace(string(output)), `"`)
	store := "macOS login keychain (SSL)"
	switch {
	case err != nil:
		i.result(store, "", err)
	case !filepath.IsAbs(keychain):
		i.result(store, "", errors.New("could not resolve the user's login keychain path"))
	default:
		_, err := i.run(security, "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", keychain, i.rootFile)
		i.result(fmt.Sprintf("%s %q", store, keychain), "", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		i.result("macOS browser discovery", "", err)
		return
	}
	for _, browser := range []struct{ name, bundle, id string }{
		{"Safari", "Safari.app", "com.apple.Safari"},
		{"Google Chrome", "Google Chrome.app", "com.google.Chrome"},
		{"Microsoft Edge", "Microsoft Edge.app", "com.microsoft.edgemac"},
		{"Firefox", "Firefox.app", "org.mozilla.firefox"},
	} {
		var contents string
		for _, base := range []string{"/System/Applications", "/Applications", filepath.Join(home, "Applications")} {
			candidate := filepath.Join(base, browser.bundle, "Contents")
			plist := filepath.Join(candidate, "Info.plist")
			if installedFile(plist) == "" {
				continue
			}
			id, err := i.run("/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", "-o", "-", plist)
			if err == nil && strings.EqualFold(strings.TrimSpace(string(id)), browser.id) {
				contents = candidate
				break
			}
		}
		if contents == "" {
			i.result(browser.name, "browser absent", nil)
		} else if browser.name == "Firefox" {
			policy, err := i.macFirefoxRoots(home, contents)
			i.checkFirefoxRoots(filepath.Join(home, "Library", "Application Support", "Firefox"), policy, err)
		}
	}
}

func (i *trustInstaller) macFirefoxRoots(home, contents string) (firefoxRootPolicy, error) {
	for _, dir := range []string{
		filepath.Join("/Library/Managed Preferences", filepath.Base(home)),
		"/Library/Managed Preferences",
		filepath.Join(home, "Library", "Preferences"),
		"/Library/Preferences",
	} {
		path := filepath.Join(dir, "org.mozilla.firefox.plist")
		found, err := regularFile(path)
		if err != nil {
			return firefoxRootPolicy{}, err
		}
		if !found {
			continue
		}
		data, err := i.run("/usr/bin/plutil", "-convert", "json", "-o", "-", path)
		if err != nil {
			return firefoxRootPolicy{}, err
		}
		var policy struct {
			EnterprisePoliciesEnabled bool
			firefoxPolicies
		}
		if err := json.Unmarshal(data, &policy); err != nil {
			return firefoxRootPolicy{}, fmt.Errorf("read %q: %w", path, err)
		}
		if policy.EnterprisePoliciesEnabled {
			return policy.enterpriseRoots()
		}
	}
	return readFirefoxPolicies(filepath.Join(contents, "Resources", "distribution"))
}
