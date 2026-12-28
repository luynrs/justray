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
	tunFlag, _ := cmd.Flags().GetBool("tun")
	proxy, _ := cmd.Flags().GetBool("proxy")
	if tunFlag && proxy {
		return errors.New("cannot use both --tun and --proxy")
	}
	var tun *bool
	if tunFlag || proxy {
		tun = &tunFlag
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
		err = a.client.Connect(ctx, ref, tun)
		stop()
	case tun != nil && (snapshot.Status.Tun != *tun || snapshot.Status.Error != ""):
		stop := a.spin("Switching to " + strings.ToUpper(modeWord(*tun)))
		err = a.client.SetTun(ctx, *tun)
		stop()
	default:
		a.report(snapshot)
		return nil
	}

	if errors.Is(err, ipc.ErrElevate) {
		stop := a.spin("Granting permissions")
		snapshot, err = a.client.AwaitTun(ctx, ref)
		stop()
	} else if err == nil {
		snapshot, err = a.client.Current(ctx)
	}
	if err != nil {
		return err
	}
	if st := snapshot.Status; !st.Connected || st.NodeRef != ref || tun != nil && st.Tun != *tun {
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
	if node.Ref() != snapshot.Selected {
		return target{}, fmt.Errorf("node %w: %s", errNotFound, snapshot.Selected.NodeID)
	}
	return target{node.Ref(), node.NodeID, a.clean(node.Name)}, nil
}

func (a *app) report(snapshot ipc.Snapshot) {
	a.headline(snapshot.Status)
	a.details(snapshot.Status, snapshot.Nodes)
}
