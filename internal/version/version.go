package version

import "fmt"

var (
	Version = "0.1.0-dev"
	Commit  = "unknown"
)

func String() string {
	return fmt.Sprintf("crev %s (%s)", Version, Commit)
}
