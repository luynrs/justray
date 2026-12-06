package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

var probeCmd = &cobra.Command{
	Use:     "probe [sub | id | name]",
	Short:   "Probe node latencies",
	GroupID: cmdGroup,
	Args:    cobra.MaximumNArgs(1),
}

func (a *app) probe(cmd *cobra.Command, args []string) error {
	asRegex, _ := cmd.Flags().GetBool("regex")
	if asRegex && len(args) == 0 {
		return errors.New("missing regex pattern")
	}
	snapshot, err := a.client.Snapshot(cmd.Context())
	if err != nil {
		return err
	}
	a.style(snapshot.Settings)
	if len(snapshot.Nodes) == 0 {
		out(style.Gray.Render("No nodes to probe. Add a subscription first: " + cmd.Root().CommandPath() + " subscription add <url>"))
		return nil
	}

	var subID, nodeID, spinnerText string
	if len(args) == 0 {
		spinnerText = "Probing nodes"
	} else {
		key := args[0]
		sub, subErr := match(a.terminal, key, "subscription", snapshot.Subscriptions, func(s ipc.Subscription) (string, string) { return s.SubscriptionID, s.Name }, asRegex)
		if subErr == nil {
			subID = sub.SubscriptionID
			spinnerText = "Probing " + a.clean(sub.Name)
		} else if !errors.Is(subErr, errNotFound) {
			return subErr
		} else {
			node, nodeErr := match(a.terminal, key, "node", snapshot.Nodes, func(n ipc.Node) (string, string) { return n.NodeID, n.Name }, asRegex)
			if nodeErr == nil {
				subID = node.SubscriptionID
				nodeID = node.NodeID
				spinnerText = "Probing " + a.clean(node.Name)
			} else if !errors.Is(nodeErr, errNotFound) {
				return nodeErr
			} else {
				return fmt.Errorf("subscription or node not found: %s", key)
			}
		}
	}

	stop := a.spin(spinnerText)
	probeErr := a.client.Probe(cmd.Context(), subID, nodeID)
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

	if nodeID != "" {
		n := lookup(domain.NodeRef{SubscriptionID: subID, NodeID: nodeID}, snapshot.Nodes)
		if n.NodeID == "" {
			return fmt.Errorf("node not found: %s", nodeID)
		}
		if probeErr == nil {
			a.done("Probed " + a.clean(n.Name))
		}
		lat := style.Gray.Render("not tested")
		if n.Probed && !n.Alive {
			lat = style.Red.Render(n.Latency())
		} else if n.Probed {
			lat = style.Green.Render(n.Latency())
		}
		pairs := append([][2]string{{"Latency", lat}}, a.fields(n)...)
		if n.Error != "" {
			pairs = append(pairs, [2]string{"Error", a.clean(n.Error)})
		}
		fields(pairs...)
		return probeErr
	}

	nodes := snapshot.Nodes
	subs := snapshot.Subscriptions
	if subID != "" {
		nodes = slices.DeleteFunc(nodes, func(n ipc.Node) bool { return n.SubscriptionID != subID })
		subs = slices.DeleteFunc(subs, func(s ipc.Subscription) bool { return s.SubscriptionID != subID })
		name := subID
		if len(subs) > 0 {
			name = a.clean(subs[0].Name)
		}
		if probeErr == nil {
			a.done("Probed " + name)
		}
	} else {
		noun := "nodes"
		if len(nodes) == 1 {
			noun = "node"
		}
		if probeErr == nil {
			a.done(fmt.Sprintf("Probed %d %s", len(nodes), noun))
		}
	}
	a.tree(subs, nodes)
	for _, n := range nodes {
		if n.Latency() == "failed" && n.Error != "" {
			out("  " + a.name(n.Name, n.NodeID) + style.Gray.Render(": "+a.clean(n.Error)))
		}
	}
	return probeErr
}

func init() {
	probeCmd.Flags().BoolP("regex", "r", false, "Match subscription or node name by regular expression")
}
