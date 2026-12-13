package web

import (
	"regexp"
	"runtime/debug"
	"strings"
)

// AppVersion is Shipwerk's own version, as go build stamped it from Git:
// the tag on a tagged commit, otherwise a pseudo-version with the commit.
type AppVersion struct {
	Full  string // as stamped, e.g. v1.2.0 or v0.0.0-20261211120000-abcdef123456+dirty
	Short string // for the top bar, e.g. v1.2.0 or dev abcdef1
}

// pseudo matches Go pseudo-versions: base-timestamp-commit.
var pseudo = regexp.MustCompile(`^v\d+\.\d+\.\d+-(?:\d+\.)?(?:0\.)?\d{14}-([0-9a-f]{12})(\+dirty)?$`)

// buildVersion reads the binary's version; ok is false without one.
func buildVersion() (AppVersion, bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return AppVersion{}, false
	}
	return versionOf(info.Main.Version)
}

func versionOf(v string) (AppVersion, bool) {
	switch {
	case v == "" || v == "(devel)":
		return AppVersion{}, false
	case pseudo.MatchString(v):
		m := pseudo.FindStringSubmatch(v)
		short := "dev " + m[1][:7]
		if m[2] != "" {
			short += "+dirty"
		}
		return AppVersion{Full: v, Short: short}, true
	}
	return AppVersion{Full: v, Short: strings.TrimSuffix(v, "+dirty")}, true
}

// BuildVersion is Shipwerk's own version as stamped (AppVersion.Full).
func BuildVersion() (string, bool) {
	v, ok := buildVersion()
	return v.Full, ok
}
