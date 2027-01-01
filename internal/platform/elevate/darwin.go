//go:build darwin

package elevate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
)

const helperPath = "/Library/PrivilegedHelperTools/justrayd"

func Needed(err error) bool {
	return errors.Is(err, os.ErrPermission) && os.Geteuid() != 0
}

func Restart(_ *os.File, args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	command := "HOME=" + quote(home) + " JUSTRAY_UID=" + strconv.Itoa(os.Getuid()) + " JUSTRAY_GID=" + strconv.Itoa(os.Getgid()) +
		" JUSTRAY_DAEMON_PATH=" + quote(exe) + " " + quote(helperPath)
	for _, arg := range args {
		command += " " + quote(arg)
	}
	command += " </dev/null >/dev/null 2>&1 &"
	if installed := open(exe, helperPath, 0, 0o755); installed != nil {
		lock.Close(installed)
	} else {
		command = "/usr/bin/install -d -o root -g wheel -m 0755 /Library/PrivilegedHelperTools && " +
			"/usr/bin/install -o root -g wheel -m 0755 " + quote(exe) + " " + helperPath +
			" && { " + command + " }"
	}
	script := `do shell script "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(command) + `" with administrator privileges`
	ctx, cancel := context.WithTimeout(context.Background(), ipc.Timeout-time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, "osascript", "-e", script)
	process.WaitDelay = time.Second
	if output, err := process.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("cannot start helper: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func TakeReservation(string) (*os.File, error) { return nil, nil }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
