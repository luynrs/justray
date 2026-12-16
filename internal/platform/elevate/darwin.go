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

const helper = "/Library/PrivilegedHelperTools/justrayd"

func Needed(err error) bool {
	return errors.Is(err, os.ErrPermission) && os.Geteuid() != 0
}

func Restart(*os.File) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	command := "HOME=" + quote(home) + " JUSTRAY_UID=" + strconv.Itoa(os.Getuid()) + " JUSTRAY_GID=" + strconv.Itoa(os.Getgid()) +
		" JUSTRAY_DAEMON_PATH=" + quote(self) + " " + quote(helper)
	for _, arg := range os.Args[1:] {
		command += " " + quote(arg)
	}
	command += " </dev/null >/dev/null 2>&1 &"
	if cached := open(self, helper, 0, 0o755); cached != nil {
		lock.Close(cached)
	} else {
		command = "/usr/bin/install -d -o root -g wheel -m 0755 /Library/PrivilegedHelperTools && " +
			"/usr/bin/install -o root -g wheel -m 0755 " + quote(self) + " " + helper +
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
		return fmt.Errorf("start helper failed (%w, %s)", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func TakeReservation(string) (*os.File, error) { return nil, nil }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
