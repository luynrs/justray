package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/version"
)

var versionCmd = &cobra.Command{
	Use:    "version",
	Hidden: true,
	Args:   cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		out(strings.TrimRight(versionBlock(), "\n"))
	},
}

func versionBlock() string {
	bin := "justray"
	if len(os.Args) > 0 && os.Args[0] != "" {
		bin = filepath.Base(os.Args[0])
	}
	p := runtime.GOOS + "/" + runtime.GOARCH
	text := fmt.Sprintf("%s version %s (%s)\n", bin, version.Current, p)
	if version.Current != "unknown" {
		text += "https://github.com/luynrs/justray/releases/tag/" + version.String() + "\n"
	}
	return text
}
