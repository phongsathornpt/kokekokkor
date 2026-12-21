// Package version exposes the build identity of the binary. Release builds
// inject Version, Commit, and Date through -ldflags; `go install` builds fall
// back to the module version recorded in runtime/debug.ReadBuildInfo.
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Overridden at link time:
//
//	-X github.com/phongsathornpt/kokekokkor/internal/version.Version=v1.2.3
//	-X github.com/phongsathornpt/kokekokkor/internal/version.Commit=<sha>
//	-X github.com/phongsathornpt/kokekokkor/internal/version.Date=<RFC3339>
var (
	Version = "devel"
	Commit  = ""
	Date    = ""
)

// Info is the resolved build identity of the running binary.
type Info struct {
	Version   string `json:"version"`
	GoVersion string `json:"go_version"`
	Commit    string `json:"commit,omitempty"`
	Modified  bool   `json:"modified,omitempty"`
	Date      string `json:"date,omitempty"`
}

// Get resolves link-time values first and fills the gaps from the embedded
// build info, so source builds and `go install module@version` builds report
// something useful without any release plumbing.
func Get() Info {
	info := Info{
		Version:   Version,
		GoVersion: runtime.Version(),
		Commit:    Commit,
		Date:      Date,
	}
	build, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	if build.GoVersion != "" {
		info.GoVersion = build.GoVersion
	}
	if info.Version == "" || info.Version == "devel" {
		if build.Main.Version != "" && build.Main.Version != "(devel)" {
			info.Version = build.Main.Version
		}
	}
	for _, setting := range build.Settings {
		switch setting.Key {
		case "vcs.revision":
			if info.Commit == "" {
				info.Commit = setting.Value
			}
		case "vcs.modified":
			info.Modified = setting.Value == "true"
		}
	}
	return info
}

// String renders a one-line human-readable build identity for CLI output.
func String() string {
	info := Get()
	line := fmt.Sprintf("kokekokkor %s (%s)", info.Version, info.GoVersion)
	if info.Commit != "" {
		commit := info.Commit
		if len(commit) > 12 {
			commit = commit[:12]
		}
		line += " commit " + commit
	}
	if info.Date != "" {
		line += " built " + info.Date
	}
	if info.Modified {
		line += " dirty"
	}
	return line
}
