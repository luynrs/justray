package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/ipc"
)

var probeCmd = &cobra.Command{
	Use:   "probe [id | name | --regex pattern]",
	Short: "Probe a node, a subscription or all nodes",
}

func (a *app) probe(cmd *cobra.Command, args []string) error {
	snapshot, err := a.open(cmd)
	if err != nil {
		return err
	}
	if len(snapshot.Nodes) == 0 {
		out(style.Gray.Render("No nodes to probe. Add a subscription first: " + cmd.Root().CommandPath() + " subscription add <url>"))
		return nil
	}

	item := target{name: "nodes"}
	if len(args) > 0 {
		item, err = a.match(cmd, args[0], snapshot)
		if err != nil {
			return err
		}
	}

	stop := a.spin("Probing " + item.name)
	probeErr := a.client.Probe(cmd.Context(), item.SubscriptionID, item.NodeID)
	stop()
	if errors.Is(probeErr, context.Canceled) {
		return probeErr
	}

	snapshot, err = a.client.Snapshot(cmd.Context())
	if err != nil {
		return cmp.Or(probeErr, err)
	}
	if probeErr != nil {
		out(style.Gray.Render("Last known results"))
	}

	if item.NodeID != "" {
		n := lookup(item.NodeRef, snapshot.Nodes)
		if n.NodeID == "" {
			return fmt.Errorf("node %w: %s", errNotFound, item.NodeID)
		}
		if probeErr == nil {
			a.done("Probed " + a.clean(n.Name))
		}
		pairs := append([][2]string{{"Latency", latency(n)}}, a.nodeFields(n)...)
		if n.Error != "" {
			pairs = append(pairs, [2]string{"Error", a.clean(n.Error)})
		}
		fields(pairs...)
		return probeErr
	}

	subs := snapshot.Subscriptions
	if subID := item.SubscriptionID; subID != "" {
		subs = slices.DeleteFunc(subs, func(s ipc.Subscription) bool { return s.SubscriptionID != subID })
		if probeErr == nil {
			a.done("Probed " + item.name)
		}
	} else if probeErr == nil {
		noun := "nodes"
		if len(snapshot.Nodes) == 1 {
			noun = "node"
		}
		a.done(fmt.Sprintf("Probed %d %s", len(snapshot.Nodes), noun))
	}
	a.tree(subs, snapshot.Nodes)
	return probeErr
}

func init() {
	probeCmd.Flags().BoolP("regex", "r", false, "Match subscription or node name by regular expression")
}
