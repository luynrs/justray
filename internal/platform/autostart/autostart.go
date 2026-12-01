package autostart

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func Current(ctx context.Context) (string, error) {
	enabled, err := enabled(ctx)
	if err != nil {
		return "", fmt.Errorf("read autostart: %w", err)
	}
	if enabled {
		return "on", nil
	}
	return "off", nil
}

func Set(ctx context.Context, wantEnabled bool) error {
	var err error
	if wantEnabled {
		err = enable(ctx)
	} else {
		err = disable(ctx)
	}
	if err != nil {
		return err
	}
	actual, err := enabled(ctx)
	if err == nil && actual != wantEnabled {
		err = errors.New("autostart state did not change")
	}
	return err
}

func run(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return output, ctx.Err()
	}
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", cmd.Args[0], err, strings.TrimSpace(string(output)))
	}
	return output, err
}
