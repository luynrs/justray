package version

import "strings"

var Version = "1.9.8-a.3"

func String() string {
	return "v" + strings.TrimPrefix(Version, "v")
}
