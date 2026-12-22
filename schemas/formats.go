package schemas

import (
	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// isFormatName reports whether a format is one this release checks: the text that the
// operators compare. Any other shape of text is a project's own pattern.
func isFormatName(format any) bool {
	switch format {
	case "date-time", "date", "semver":
		return true
	}
	return false
}

// matchesFormat reports whether text meets a format, which any text does for one this release does not read.
func matchesFormat(format any, text string) bool {
	switch format {
	case "date-time":
		_, ok := featurevisor.ParsePortableTimestamp(text)
		return ok
	case "date":
		// A day that exists, in the years timestamps cover.
		if len(text) != 10 {
			return false
		}
		_, ok := featurevisor.ParsePortableTimestamp(text + "T00:00:00Z")
		return ok
	case "semver":
		return featurevisor.IsValidVersion(text)
	}
	return true
}
