package gitlab

import (
	"strconv"
	"strings"
)

// MinMergeRequestDiffsVersion is the first GitLab release that serves
// GET .../merge_requests/:iid/diffs. Older instances 404 that route.
const MinMergeRequestDiffsVersion = "15.7"

// SupportsMergeRequestDiffs reports whether version (GitLab /version
// payload, e.g. "18.2.1-ee") is 15.7 or newer. Unparseable strings are
// treated as too old so doctor fails closed.
func SupportsMergeRequestDiffs(version string) bool {
	major, minor, ok := parseMajorMinor(version)
	if !ok {
		return false
	}
	return major > 15 || (major == 15 && minor >= 7)
}

func parseMajorMinor(version string) (major, minor int, ok bool) {
	s := version
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || parts[0] == "" {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return 0, 0, false
	}
	if len(parts) == 1 {
		return major, 0, true
	}
	minor, err = strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return 0, 0, false
	}
	return major, minor, true
}
