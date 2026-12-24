// Package names contains shared project naming rules.
package names

import "regexp"

var projectName = regexp.MustCompile(`^[a-z0-9_-]+$`)

// MatchesProjectNamePattern checks the project pod name syntax.
func MatchesProjectNamePattern(name string) bool {
	return projectName.MatchString(name)
}
