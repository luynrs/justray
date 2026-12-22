package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/ipc"
)

var upCmd = &cobra.Command{
	Use:   "up [id | name | --regex pattern]",
	Short: "Connect to a node or resume the last connection",
}

func (a *app) up(cmd *cobra.Command, args []string) error {
	tun, _ := cmd.Flags().GetBool("tun")
	proxy, _ := cmd.Flags().GetBool("proxy")
	if tun && proxy {
		return errors.New("cannot use both --tun and --proxy")
	}
	var mode *bool
	if tun || proxy {
		mode = &tun
	}
	ctx := cmd.Context()

	snapshot, err := a.open(cmd)
	if err != nil {
		return err
	}
	ref := snapshot.Status.NodeRef
	switch {
	case len(args) > 0 || !snapshot.Status.Connected:
		node, matchErr := a.upNode(args, snapshot)
		if matchErr != nil {
			return matchErr
		}
		ref = node.NodeRef
		stop := a.spin("Connecting to " + node.name)
		err = a.client.Connect(ctx, ref, mode)
		stop()
	case mode != nil:
		stop := a.spin("Switching to " + strings.ToUpper(modeWord(*mode)))
		err = a.client.SetTun(ctx, *mode)
		stop()
	default:
		a.report(snapshot)
		return nil
	}

	if errors.Is(err, ipc.ErrElevate) {
		if mode == nil {
			mode = new(true)
		}
		stop := a.spin("Granting permissions")
		snapshot, err = a.client.AwaitConnection(ctx, ref, mode)
		stop()
	} else if err == nil {
		snapshot, err = a.client.Snapshot(ctx)
	}
	if err != nil {
		return err
	}
	if st := snapshot.Status; !st.Connected || st.NodeRef != ref || mode != nil && st.Tun != *mode {
		return errors.New("requested connection is not active")
	}
	a.report(snapshot)
	return nil
}

func init() {
	upCmd.Flags().Bool("tun", false, "Connect in TUN mode")
	upCmd.Flags().Bool("proxy", false, "Connect in proxy mode")
	upCmd.Flags().BoolP("regex", "r", false, "Match node name by regular expression")
}

func (a *app) upNode(args []string, snapshot ipc.Snapshot) (target, error) {
	if len(args) > 0 {
		return a.match(upCmd, args[0], snapshot)
	}
	if snapshot.Selected.NodeID == "" {
		return target{}, errors.New("no node selected")
	}
	node := lookup(snapshot.Selected, snapshot.Nodes)
	if node.NodeID == "" {
		return target{}, fmt.Errorf("node %w: %s", errNotFound, snapshot.Selected.NodeID)
	}
	return target{node.Ref(), node.NodeID, a.clean(node.Name)}, nil
}

func (a *app) report(snapshot ipc.Snapshot) {
	a.headline(snapshot.Status)
	a.details(snapshot.Status, snapshot.Nodes)
}
