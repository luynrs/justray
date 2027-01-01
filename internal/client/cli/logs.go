package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/ipc"
)

var logsCmd = &cobra.Command{
	Use:       "logs [daemon | engine]",
	Short:     "View logs",
	Args:      cobra.MaximumNArgs(1),
	ValidArgs: []string{"daemon", "engine"},
	RunE:      logs,
}

func init() {
	logsCmd.Flags().BoolP("follow", "f", false, "Follow log output")
}

func logs(cmd *cobra.Command, args []string) error {
	target := "daemon"
	if len(args) > 0 {
		target = strings.ToLower(args[0])
	}
	dir, err := ipc.Dir()
	if err != nil {
		return err
	}
	var logPath string
	switch target {
	case "daemon":
		logPath = ipc.DaemonLog(dir)
	case "engine":
		logPath = ipc.EngineLog(dir)
	default:
		return fmt.Errorf("unknown log target: %s", target)
	}

	follow, _ := cmd.Flags().GetBool("follow")
	for offset := int64(0); ; {
		if offset, err = copyLog(cmd.OutOrStdout(), logPath, offset); err != nil || !follow {
			return err
		}
		select {
		case <-cmd.Context().Done():
			return nil
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// copy what was added after offset, from the start if the log was cleared
func copyLog(out io.Writer, path string, offset int64) (int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() < offset {
		offset = 0
	}
	n, err := io.Copy(out, io.NewSectionReader(f, offset, info.Size()-offset))
	return offset + n, err
}
