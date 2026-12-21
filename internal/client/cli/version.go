package cli

import (
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/version"
)

var versionCmd = &cobra.Command{
	Use:    "version",
	Hidden: true,
	Args:   cobra.NoArgs,
	Run: func(*cobra.Command, []string) {
		out(strings.TrimRight(versionBlock(), "\n"))
	},
}

func versionBlock() string {
	ver := strings.TrimPrefix(version.String(), "v")
	if date := commitDate(); date != "" {
		ver += " (" + date + ")"
	}
	return style.Gray.Render(style.DetectTTY("").Sep()) + " " + style.Blue.Bold(true).Render("JustRay") + "\n" +
		fieldsText(
			[2]string{"Version", ver},
			[2]string{"Platform", runtime.GOOS + "/" + runtime.GOARCH},
		) + "\n"
}

func commitDate() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.time" && len(s.Value) >= len("2006-01-02") {
			return s.Value[:len("2006-01-02")]
		}
	}
	return ""
}
