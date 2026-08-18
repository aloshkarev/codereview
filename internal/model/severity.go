package model

import (
	"fmt"
	"strings"
)

type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityMinor    Severity = "minor"
	SeverityMajor    Severity = "major"
	SeverityCritical Severity = "critical"
	SeverityBlocker  Severity = "blocker"
)

func (s Severity) String() string { return string(s) }

func (s Severity) Rank() int {
	switch s {
	case SeverityInfo:
		return 0
	case SeverityMinor:
		return 1
	case SeverityMajor:
		return 2
	case SeverityCritical:
		return 3
	case SeverityBlocker:
		return 4
	default:
		return -1
	}
}

func (s Severity) Valid() bool {
	switch s {
	case SeverityInfo, SeverityMinor, SeverityMajor, SeverityCritical, SeverityBlocker:
		return true
	default:
		return false
	}
}

func ParseSeverity(s string) (Severity, error) {
	got := Severity(strings.ToLower(s))
	if !got.Valid() {
		return "", fmt.Errorf("invalid severity %q", s)
	}
	return got, nil
}
