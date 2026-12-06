//go:build linux

package autostart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const unit = `[Unit]
Description=justray background daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=:"%s"
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`

func path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", "justrayd.service"), nil
}

// enabled counts foreign units as enabled too
func enabled(ctx context.Context) (bool, error) {
	path, err := path()
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	output, err := run(ctx, exec.CommandContext(ctx, "systemctl", "--user", "is-enabled", "justrayd.service"))
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false, err
	}
	switch strings.TrimSpace(string(output)) {
	case "disabled", "masked", "masked-runtime", "linked", "linked-runtime", "not-found":
		return false, nil
	}
	return false, err
}

func symlinked(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func enable(ctx context.Context) error {
	path, err := path()
	if err != nil {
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
	if err := os.WriteFile(path, fmt.Appendf(nil, unit, strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(bin)), 0o600); err != nil {
		return err
	}
	if _, err := run(ctx, exec.CommandContext(ctx, "systemctl", "--user", "daemon-reload")); err != nil {
		return err
	}
	_, err = run(ctx, exec.CommandContext(ctx, "systemctl", "--user", "enable", "justrayd.service"))
	return err
}

func disable(ctx context.Context) error {
	path, err := path()
	if err != nil {
		return err
	}
	if symlinked(path) {
		return fmt.Errorf("%s is managed elsewhere", path)
	}

	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := run(ctx, exec.CommandContext(ctx, "systemctl", "--user", "disable", "justrayd.service")); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = run(ctx, exec.CommandContext(ctx, "systemctl", "--user", "daemon-reload"))
	return err
}
