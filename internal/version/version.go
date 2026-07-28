package version

import (
	"fmt"
	"runtime/debug"
)

var (
	version = "dev"
	commit  = ""
	date    = ""
)

const (
	devVersion       = "dev"
	unknownCommit    = "none"
	unknownDate      = "unknown"
	develPlaceholder = "(devel)"
	shortCommitLen   = 12
)

func Version() string {
	if version != "" && version != devVersion {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if main := info.Main.Version; main != "" && main != develPlaceholder {
			return main
		}
	}
	return devVersion
}

func Commit() string {
	if commit != "" {
		return commit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if rev, modified := vcsRevision(info); rev != "" {
			if modified {
				return rev + "-dirty"
			}
			return rev
		}
	}
	return unknownCommit
}

func Date() string {
	if date != "" {
		return date
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if t := vcsSetting(info, "vcs.time"); t != "" {
			return t
		}
	}
	return unknownDate
}

func Info() string {
	return fmt.Sprintf("%s (commit %s, built %s)", Version(), Commit(), Date())
}

func vcsSetting(info *debug.BuildInfo, key string) string {
	for _, s := range info.Settings {
		if s.Key == key {
			return s.Value
		}
	}
	return ""
}

func vcsRevision(info *debug.BuildInfo) (string, bool) {
	rev := vcsSetting(info, "vcs.revision")
	if len(rev) > shortCommitLen {
		rev = rev[:shortCommitLen]
	}
	return rev, vcsSetting(info, "vcs.modified") == "true"
}
