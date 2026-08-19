package gitlab

import "testing"

func TestSupportsMergeRequestDiffs(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"15.7.0", true},
		{"15.7.0-ee", true},
		{"15.7", true},
		{"15.8.1-ee", true},
		{"16.0", true},
		{"18.2.1-ee", true},
		{"15.6.9-ee", false},
		{"15.6", false},
		{"14.10.5", false},
		{"", false},
		{"not-a-version", false},
	}
	for _, tc := range cases {
		if got := SupportsMergeRequestDiffs(tc.version); got != tc.want {
			t.Errorf("SupportsMergeRequestDiffs(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}
