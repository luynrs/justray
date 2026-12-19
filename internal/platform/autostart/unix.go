//go:build darwin || linux

package autostart

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/luynrs/justray/internal/ipc"
)

const label = "com.github.luynrs.justrayd"

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return out, err
}

func path() (string, error) {
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", "justrayd.service"), nil
}

func guiDomain() string {
	if os.Geteuid() == 0 {
		return "gui/" + cmp.Or(os.Getenv("JUSTRAY_UID"), strconv.Itoa(os.Getuid()))
	}
	return "gui/" + strconv.Itoa(os.Getuid())
}

func symlinked(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func enabled(ctx context.Context) (bool, error) {
	path, err := path()
	if err != nil {
		return false, err
	}
	stat := os.Lstat
	if runtime.GOOS == "darwin" {
		stat = os.Stat
	}
	if _, err := stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if runtime.GOOS == "linux" {
		// enabled counts foreign units as enabled too
		output, err := run(ctx, "systemctl", "--user", "is-enabled", "justrayd.service")
		if err == nil {
			return true, nil
		}
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			return false, err
		}
		switch strings.TrimSpace(string(output)) {
		case "disabled", "masked", "masked-runtime", "linked", "linked-runtime", "not-found":
			return false, nil
		}
		return false, err
	}
	output, err := run(ctx, "launchctl", "print-disabled", guiDomain())
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == strconv.Quote(label) && fields[1] == "=>" {
			switch fields[2] {
			case "false", "enabled":
				return true, nil
			case "true", "disabled":
				return false, nil
			default:
				return false, errors.New("unrecognized launchctl state: " + fields[2])
			}
		}
	}
	return true, nil
}

func enable(ctx context.Context) error {
	path, err := path()
	if err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		if bin == "/Library/PrivilegedHelperTools/justrayd" {
			bin = cmp.Or(os.Getenv("JUSTRAY_DAEMON_PATH"), bin)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := ipc.Chown(filepath.Dir(path), nil); err != nil {
			return err
		}
		var command bytes.Buffer
		_ = xml.EscapeText(&command, []byte(bin))
		if err := os.WriteFile(path, fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key><array><string>%s</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
</dict>
</plist>
`, label, command.String()), 0o600); err != nil {
			return err
		}
		if err := ipc.Chown(path, nil); err != nil {
			return err
		}
		domain := guiDomain()
		target := domain + "/" + label
		if _, err := run(ctx, "launchctl", "enable", target); err != nil {
			return err
		}
		if _, err := run(ctx, "launchctl", "print", target); err == nil {
			return nil
		}
		_, err = run(ctx, "launchctl", "bootstrap", domain, path)
		return err
	}
	if symlinked(path) {
		return fmt.Errorf("%s is managed elsewhere", path)
	}

	bin, err := exec.LookPath(os.Args[0])
	if err != nil && !errors.Is(err, exec.ErrDot) {
		if bin, err = os.Executable(); err != nil {
			return err
		}
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, fmt.Appendf(nil, `[Unit]
Description=justray background daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=:"%s"
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(bin)), 0o600); err != nil {
		return err
	}
	if _, err := run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	_, err = run(ctx, "systemctl", "--user", "enable", "justrayd.service")
	return err
}

func disable(ctx context.Context) error {
	path, err := path()
	if err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		if _, err := run(ctx, "launchctl", "disable", guiDomain()+"/"+label); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if symlinked(path) {
		return fmt.Errorf("%s is managed elsewhere", path)
	}

	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := run(ctx, "systemctl", "--user", "disable", "justrayd.service"); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = run(ctx, "systemctl", "--user", "daemon-reload")
	return err
}
