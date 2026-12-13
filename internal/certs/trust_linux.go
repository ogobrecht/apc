package certs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type linuxBrowser struct {
	name        string
	executables []string
	desktop     []string
	flatpak     string
}

func (i *trustInstaller) install() {
	home, err := os.UserHomeDir()
	if err != nil {
		i.result("Linux NSS", "", err)
		return
	}
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		data = filepath.Join(home, ".local", "share")
	}
	chrome := linuxBrowser{"Google Chrome", []string{"google-chrome", "google-chrome-stable", "google-chrome-beta", "google-chrome-unstable"},
		[]string{"google-chrome.desktop", "google-chrome-beta.desktop", "google-chrome-unstable.desktop"}, "com.google.Chrome"}
	edge := linuxBrowser{"Microsoft Edge", []string{"microsoft-edge", "microsoft-edge-stable", "microsoft-edge-beta", "microsoft-edge-dev"},
		[]string{"microsoft-edge.desktop", "microsoft-edge-beta.desktop", "microsoft-edge-dev.desktop"}, "com.microsoft.Edge"}
	firefox := linuxBrowser{"Firefox", []string{"firefox", "firefox-esr", "firefox-bin"},
		[]string{"firefox.desktop", "firefox-esr.desktop", "org.mozilla.firefox.desktop"}, "org.mozilla.firefox"}

	var shared []string
	for _, browser := range []linuxBrowser{chrome, edge} {
		if i.linuxBrowserPresent(browser, data) {
			shared = append(shared, browser.name)
		}
	}
	tool, _ := exec.LookPath("certutil")
	if len(shared) > 0 {
		legacy := filepath.Join(home, ".pki", "nssdb")
		current := filepath.Join(data, "pki", "nssdb")
		path := current
		found, err := nssInitialized(legacy)
		if found || err != nil {
			path = legacy
		}
		store := fmt.Sprintf("%s NSS Shared DB %q", strings.Join(shared, " and "), path)
		if err != nil {
			i.result(store, "", err)
		} else {
			i.installNSS(tool, store, path)
		}
	}
	if i.linuxBrowserPresent(firefox, data) {
		i.installLinuxFirefox(tool, home)
	}
}

func (i *trustInstaller) installLinuxFirefox(tool, home string) {
	config := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) {
		config = filepath.Join(home, ".config")
	}
	seen := make(map[string]bool)
	registryFailed := false
	for _, dir := range []string{
		filepath.Join(home, ".mozilla", "firefox"),
		filepath.Join(config, "mozilla", "firefox"),
	} {
		profiles, err := firefoxProfiles(dir)
		if err != nil {
			registryFailed = true
			i.result(fmt.Sprintf("Firefox profile registry %q", dir), "", err)
		}
		for _, path := range profiles {
			if seen[path] {
				continue
			}
			seen[path] = true
			i.installNSS(tool, fmt.Sprintf("Firefox profile NSS DB %q", path), path)
		}
	}
	if len(seen) == 0 && !registryFailed {
		i.result("Firefox", "no initialized profiles; launch Firefox and rerun", nil)
	}
}

func (i *trustInstaller) linuxBrowserPresent(browser linuxBrowser, data string) bool {
	dataDirs := os.Getenv("XDG_DATA_DIRS")
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	native, confined := false, false
	for _, name := range browser.executables {
		path, _ := exec.LookPath(name)
		if path != "" {
			resolved, _ := filepath.EvalSymlinks(path)
			if strings.HasPrefix(path, "/snap/") || resolved == "/usr/bin/snap" {
				confined = true
			} else {
				native = true
			}
		}
		confined = confined || installedFile(filepath.Join("/snap/bin", name)) != ""
	}
	for _, base := range append([]string{data}, filepath.SplitList(dataDirs)...) {
		if !filepath.IsAbs(base) {
			continue
		}
		for _, name := range browser.desktop {
			if installedFile(filepath.Join(base, "applications", name)) != "" {
				switch {
				case strings.HasPrefix(base, "/var/lib/snapd/"), strings.Contains(base, "/flatpak/exports/"):
					confined = true
				default:
					native = true
				}
			}
		}
	}
	confined = confined || installedFile(
		filepath.Join(data, "flatpak", "exports", "share", "applications", browser.flatpak+".desktop"),
		filepath.Join("/var/lib/flatpak/exports/share/applications", browser.flatpak+".desktop"),
	) != ""
	if confined {
		i.result(browser.name, "Snap or Flatpak package outside current installer scope", nil)
	}
	if !native && !confined {
		i.result(browser.name, "browser absent", nil)
	}
	return native
}

func nssInitialized(dir string) (bool, error) {
	return regularFile(filepath.Join(dir, "cert9.db"))
}

func (i *trustInstaller) installNSS(tool, store, dir string) {
	found, err := nssInitialized(dir)
	switch {
	case err != nil:
		i.result(store, "", err)
	case !found:
		i.result(store, "uninitialized; launch the browser or profile and rerun", nil)
	case tool == "":
		i.result(store, "", fmt.Errorf("NSS certutil is required (for example libnss3-tools or nss-tools)"))
	default:
		_, err := i.run(tool, "-d", "sql:"+dir, "-A", "-t", "C,,", "-n", i.identity, "-i", i.rootFile)
		i.result(store, "", err)
	}
}
