package autostart

import (
	"context"
	"errors"
	"fmt"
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

func Set(ctx context.Context, want bool) error {
	change := disable
	if want {
		change = enable
	}
	if err := change(ctx); err != nil {
		return err
	}
	got, err := enabled(ctx)
	if err == nil && got != want {
		err = errors.New("autostart state did not change")
	}
	return err
}
