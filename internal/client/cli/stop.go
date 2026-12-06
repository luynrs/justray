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
	Use:     "stop",
	Short:   "Stop daemon",
	GroupID: cmdGroup,
	Args:    cobra.NoArgs,
}

func (a *app) stop(cmd *cobra.Command, args []string) error {
	dir, err := ipc.Dir()
	if err != nil {
		return err
	}
	socket := ipc.Socket(dir)
	ctx := cmd.Context()
	client := ipc.New(socket)
	if err := client.Ping(ctx); err != nil {
		if !errors.Is(err, ipc.ErrNoDaemon) && !errors.Is(err, ipc.ErrVersion) && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if errors.Is(err, ipc.ErrNoDaemon) {
			if err := waitStopped(ctx, socket, ipc.Wait); err != nil {
				return err
			}
			a.done("Daemon is not running")
			return ipc.ErrNoDaemon
		}
	}
	stop := a.spin("Stopping daemon")
	shutdownErr := client.Shutdown(ctx)
	err = waitStopped(ctx, socket, ipc.Wait)
	stop()
	if err != nil {
		if shutdownErr != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("%w (shutdown request: %v)", err, shutdownErr)
		}
		return err
	}
	a.done("Daemon stopped")
	return nil
}

func waitStopped(ctx context.Context, socket string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		unlock, err := lock.File(socket + ".lock")
		if err == nil {
			unlock()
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
