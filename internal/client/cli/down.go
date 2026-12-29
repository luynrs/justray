package cli

import (
	"cmp"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/ipc"
)

var downCmd = &cobra.Command{
	Use:   "down",
	Short: "Disconnect",
	Args:  cobra.NoArgs,
}

func (a *app) down(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	var changed bool
	err := a.open(cmd, nil)
	if err == nil {
		stop := a.spin("Disconnecting")
		changed, err = a.client.Disconnect(ctx)
		stop()
	}
	if errors.Is(err, ipc.ErrNoDaemon) {
		changed, err = disconnectOffline(ctx)
	}
	if err != nil {
		return err
	}
	if changed {
		a.done("Disconnected")
	} else {
		a.done("Already disconnected")
	}
	return nil
}

func disconnectOffline(ctx context.Context) (bool, error) {
	bin, err := justrayd()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, ipc.Timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--down").Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) > 0 {
			return false, errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return false, cmp.Or(ctx.Err(), err)
	}
	return strconv.ParseBool(strings.TrimSpace(string(out)))
}
