package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
)

var stopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop daemon",
	Args:  cobra.NoArgs,
}

func (a *app) stop(cmd *cobra.Command, _ []string) error {
	dir, err := a.initClient()
	if err != nil {
		return err
	}
	stopSpin := a.spin("Stopping daemon")
	err = a.shutdown(cmd.Context(), dir)
	stopSpin()
	if errors.Is(err, ipc.ErrNoDaemon) {
		a.done("Daemon is not running")
	} else if err == nil {
		a.done("Daemon stopped")
	}
	return err
}

func (a *app) shutdown(ctx context.Context, dir string) error {
	err := a.client.Shutdown(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, os.ErrPermission) {
		return err
	}
	if waitErr := waitStopped(ctx, ipc.Socket(dir), ipc.Wait); waitErr != nil {
		if err != nil && !errors.Is(waitErr, context.Canceled) {
			return fmt.Errorf("%w (shutdown request: %v)", waitErr, err)
		}
		return waitErr
	}
	if errors.Is(err, ipc.ErrNoDaemon) {
		return err
	}
	return nil
}

func waitStopped(ctx context.Context, socket string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		file, err := lock.Acquire(socket + ".lock")
		if err == nil {
			lock.Close(file)
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if !errors.Is(err, lock.ErrLocked) {
			return err
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errors.New("daemon stop timed out")
			}
			return ctx.Err()
		case <-time.After(ipc.Poll):
		}
	}
}
