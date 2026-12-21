// Package updatefeed defines the desktop release paths shared by the build and updater.
package updatefeed

import "regexp"

const (
	Project = "https://github.com/arixbit/xiaomu-desktop"
	Base    = "https://dl.arixbit.me/desktop/"
)

var desktopTarget = regexp.MustCompile(`^(darwin|windows|linux)-(amd64|arm64)$`)
var stableVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func IsStableVersion(version string) bool { return stableVersion.MatchString(version) }

// Archives returns the only interchangeable URLs for a stable release.
func Archives(version, target string) (primary, github string) {
	if !IsStableVersion(version) || !desktopTarget.MatchString(target) {
		return "", ""
	}
	path := "v" + version + "/xiaomu-" + version + "-" + target + ".tar.gz"
	return Base + path, Project + "/releases/download/" + path
}
