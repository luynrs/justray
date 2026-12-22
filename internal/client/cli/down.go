package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/ipc"
)

var downCmd = &cobra.Command{
	Use:   "down",
	Short: "Disconnect",
	Args:  cobra.NoArgs,
}

func (a *app) down(cmd *cobra.Command, _ []string) error {
	snapshot, err := a.open(cmd)
	if errors.Is(err, ipc.ErrNoDaemon) {
		a.done("Already disconnected")
		return nil
	}
	if err != nil {
		return err
	}
	msg := "Already disconnected"
	var stop func()
	if snapshot.Status.Connected {
		msg = "Disconnected"
		stop = a.spin("Disconnecting")
	}
	err = a.client.Disconnect(cmd.Context())
	if stop != nil {
		stop()
	}
	if err != nil {
		return err
	}
	a.done(msg)
	return nil
}
