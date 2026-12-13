package certs

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func (i *trustInstaller) install() {
	system, err := windows.GetSystemDirectory()
	if err == nil {
		_, err = i.run(filepath.Join(system, "certutil.exe"), "-user", "-addstore", "Root", i.rootFile)
	}
	i.result("Windows Current User Root", "", err)

	locations := []string{}
	for _, folder := range []*windows.KNOWNFOLDERID{
		windows.FOLDERID_ProgramFiles, windows.FOLDERID_ProgramFilesX86, windows.FOLDERID_LocalAppData,
	} {
		if path, err := windows.KnownFolderPath(folder, 0); err == nil {
			locations = append(locations, path)
		}
	}
	for _, browser := range []struct {
		name, exe, folder string
	}{
		{"Google Chrome", "chrome.exe", `Google\Chrome\Application`},
		{"Microsoft Edge", "msedge.exe", `Microsoft\Edge\Application`},
		{"Firefox", "firefox.exe", `Mozilla Firefox`},
	} {
		path := registeredBrowser(browser.exe)
		if path == "" {
			for _, location := range locations {
				path = installedFile(filepath.Join(location, browser.folder, browser.exe))
				if path != "" {
					break
				}
			}
		}
		if path == "" {
			i.result(browser.name, "browser absent", nil)
		} else if browser.name == "Firefox" {
			roaming, err := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
			if err != nil {
				i.result("Firefox profile registry", "", err)
				continue
			}
			policy, err := windowsFirefoxRoots(path)
			i.checkFirefoxRoots(filepath.Join(roaming, "Mozilla", "Firefox"), policy, err)
		}
	}
}

func registeredBrowser(exe string) string {
	name := `Software\Microsoft\Windows\CurrentVersion\App Paths\` + exe
	for _, hive := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
			key, err := registry.OpenKey(hive, name, registry.QUERY_VALUE|view)
			if err != nil {
				continue
			}
			path, valueType, err := key.GetStringValue("")
			key.Close()
			if err != nil {
				continue
			}
			if valueType == registry.EXPAND_SZ {
				path, err = registry.ExpandString(path)
				if err != nil {
					continue
				}
			}
			if filepath.IsAbs(path) && installedFile(path) != "" {
				return path
			}
		}
	}
	return ""
}

func windowsFirefoxRoots(firefox string) (firefoxRootPolicy, error) {
	const base = `Software\Policies\Mozilla\Firefox\`
	// Machine policy takes precedence over user policy.
	for _, hive := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		key, err := registry.OpenKey(hive, base+"Certificates", registry.QUERY_VALUE)
		if err == nil {
			value, _, valueErr := key.GetIntegerValue("ImportEnterpriseRoots")
			key.Close()
			if valueErr == nil {
				enabled := value != 0
				return firefoxRootPolicy{Value: &enabled, Status: "locked"}, nil
			}
			err = valueErr
		}
		if !errors.Is(err, registry.ErrNotExist) {
			return firefoxRootPolicy{}, fmt.Errorf("read Firefox ImportEnterpriseRoots policy: %w", err)
		}
		pref, err := windowsFirefoxPreference(hive, base+`Preferences\`+firefoxRootPreference)
		if err != nil || pref.Status != "" || pref.Value != nil {
			return pref, err
		}
	}
	return readFirefoxPolicies(filepath.Join(filepath.Dir(firefox), "distribution"))
}

func windowsFirefoxPreference(hive registry.Key, path string) (firefoxRootPolicy, error) {
	var pref firefoxRootPolicy
	key, err := registry.OpenKey(hive, path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return pref, nil
	}
	if err != nil {
		return pref, fmt.Errorf("read Firefox Preferences policy: %w", err)
	}
	defer key.Close()
	status, _, err := key.GetStringValue("Status")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return pref, fmt.Errorf("read Firefox %s policy status: %w", firefoxRootPreference, err)
	}
	pref.Status = status
	value, _, err := key.GetIntegerValue("Value")
	if errors.Is(err, registry.ErrNotExist) {
		return pref, nil
	}
	if err != nil {
		return pref, fmt.Errorf("read Firefox %s policy value: %w", firefoxRootPreference, err)
	}
	enabled := value != 0
	pref.Value = &enabled
	return pref, nil
}
