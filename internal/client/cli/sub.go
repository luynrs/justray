package cli

import (
	"encoding/json"
	"slices"
	"strconv"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/client/tui/tree"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

var subCmd = &cobra.Command{
	Use:     "subscription <command>",
	Aliases: []string{"sub"},
	Short:   "Manage subscriptions and manual nodes (alias: sub)",
	Args:    cobra.NoArgs,
	RunE:    func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var subAddCmd = &cobra.Command{
	Use:   "add <url>",
	Short: "Add a subscription or a node from a share link",
	Args:  cobra.ExactArgs(1),
}

func (a *app) add(cmd *cobra.Command, args []string) error {
	if err := a.connect(cmd.Context(), true, cmd.ErrOrStderr()); err != nil {
		return err
	}
	stop := a.spin("Fetching subscription")
	sub, err := a.client.AddSubscription(cmd.Context(), args[0])
	stop()
	if err != nil {
		return err
	}
	snapshot, err := a.snapshot(cmd.Context())
	if err != nil {
		a.warn(err.Error())
	}
	if sub.Refreshable {
		a.done("Added " + a.clean(sub.Name))
		a.showSubscription(sub)
		return nil
	}
	a.done("Added node to " + a.clean(sub.Name))
	count := [2]string{"Nodes", strconv.Itoa(sub.NodeCount)}
	// Nodes follow subscription order. Use the count at insertion in case another client appended a node.
	i := sub.NodeCount - 1
	for _, group := range snapshot.Subscriptions {
		if group.SubscriptionID == sub.SubscriptionID {
			break
		}
		i += group.NodeCount
	}
	nodes := snapshot.Nodes
	if i >= 0 && i < len(nodes) && nodes[i].SubscriptionID == sub.SubscriptionID && nodes[i].NodeID != "" {
		fields([2]string{"Node ID", shortID(nodes[i].NodeID)}, count)
	} else {
		fields(count)
	}
	return nil
}

func (a *app) showSubscription(sub ipc.Subscription) {
	fields(
		[2]string{"ID", sub.SubscriptionID},
		[2]string{"Nodes", strconv.Itoa(sub.NodeCount)},
		[2]string{"Traffic", a.terminal.Usage(sub.Traffic)},
	)
	a.warn(sub.Warning)
}

var subRemoveCmd = &cobra.Command{
	Use:   "remove <id | name>",
	Short: "Remove a subscription or a manually added node",
	Args:  cobra.ExactArgs(1),
}

func (a *app) remove(cmd *cobra.Command, args []string) error {
	snapshot, err := a.open(cmd)
	if err != nil {
		return err
	}
	item, err := a.match(cmd, args[0], snapshot)
	if err != nil {
		return err
	}
	stop := a.spin("Removing " + item.name)
	if item.NodeID != "" {
		err = a.client.RemoveNode(cmd.Context(), item.NodeRef)
	} else {
		err = a.client.RemoveSubscription(cmd.Context(), item.SubscriptionID)
	}
	stop()
	if err != nil {
		return err
	}
	a.done("Removed " + item.name)
	return nil
}

var subRefreshCmd = &cobra.Command{
	Use:   "refresh [id | name]",
	Short: "Refresh one or all subscriptions",
	Args:  cobra.MaximumNArgs(1),
}

func (a *app) refresh(cmd *cobra.Command, args []string) error {
	snapshot, err := a.open(cmd)
	if err != nil {
		return err
	}
	item := target{name: "all subscriptions"}
	if len(args) > 0 {
		item, err = a.match(cmd, args[0], snapshot)
		if err != nil {
			return err
		}
	} else if len(snapshot.Subscriptions) == 0 {
		out(style.Gray.Render("No subscriptions yet. Add one: " + cmd.Parent().CommandPath() + " add <url>"))
		return nil
	} else if !slices.ContainsFunc(snapshot.Subscriptions, func(s ipc.Subscription) bool { return s.Refreshable }) {
		out(style.Gray.Render("No refreshable subscriptions"))
		return nil
	}
	stop := a.spin("Refreshing " + item.name)
	refreshErr := a.client.RefreshSubscriptions(cmd.Context(), item.SubscriptionID)
	stop()
	if refreshErr == nil {
		a.done("Refreshed " + item.name)
	} else if item.SubscriptionID != "" {
		return refreshErr
	}

	snapshot, err = a.client.Snapshot(cmd.Context())
	if err != nil {
		a.warn(err.Error())
		return refreshErr
	}
	for _, sub := range snapshot.Subscriptions {
		if item.SubscriptionID != "" && sub.SubscriptionID == item.SubscriptionID {
			a.showSubscription(sub)
			break
		}
		if item.SubscriptionID == "" && sub.Warning != "" {
			a.warn(sub.Name + ": " + sub.Warning)
		}
	}
	return refreshErr
}

var subListCmd = &cobra.Command{
	Use:   "list",
	Short: "List subscriptions and their nodes",
	Args:  cobra.NoArgs,
}

func (a *app) list(cmd *cobra.Command, _ []string) error {
	snapshot, err := a.open(cmd)
	if err != nil {
		return err
	}
	subs := snapshot.Subscriptions
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		type nodeOut struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Protocol string `json:"protocol"`
			Server   string `json:"server"`
			Port     int    `json:"port"`
			Probed   bool   `json:"probed,omitempty"`
			Alive    bool   `json:"alive,omitempty"`
			Duration int    `json:"ms,omitempty"`
			Failure  string `json:"failure,omitempty"`
			Error    string `json:"error,omitempty"`
		}
		type subOut struct {
			ID      string         `json:"id"`
			Name    string         `json:"name"`
			Traffic domain.Traffic `json:"traffic,omitzero"`
			Warning string         `json:"warning,omitempty"`
			Nodes   []nodeOut      `json:"nodes"`
		}
		groups := tree.Groups(subs, snapshot.Nodes)
		result := make([]subOut, len(groups))
		for i, g := range groups {
			nodes := make([]nodeOut, len(g.Nodes))
			for j, n := range g.Nodes {
				nodes[j] = nodeOut{n.NodeID, n.Name, n.Protocol, n.Server, n.Port, n.Probed, n.Alive, n.Duration, n.Failure, n.Error}
			}
			result[i] = subOut{ID: g.Sub.SubscriptionID, Name: g.Sub.Name, Traffic: g.Sub.Traffic, Warning: g.Sub.Warning, Nodes: nodes}
		}
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}

	if len(subs) == 0 {
		out(style.Gray.Render("No subscriptions yet. Add one: " + cmd.Parent().CommandPath() + " add <url>"))
		return nil
	}
	a.tree(subs, snapshot.Nodes)
	return nil
}

func init() {
	subCmd.AddCommand(subAddCmd, subRemoveCmd, subRefreshCmd, subListCmd)
	subListCmd.Flags().Bool("json", false, "Output subscriptions as JSON")
}

func (a *app) tree(subs []ipc.Subscription, nodes []ipc.Node) {
	branch, last := "  ", "  "
	if !a.terminal {
		branch, last = style.Gray.Render("├─")+" ", style.Gray.Render("└─")+" "
	}
	var rows []struct{ name, info string }
	for i, g := range tree.Groups(subs, nodes) {
		if i > 0 {
			out("")
		}
		if !g.Sub.Refreshable {
			out(style.Bold.Render(a.clean(g.Sub.Name)))
		} else {
			out(style.Bold.Render(a.clean(g.Sub.Name)) + "  " + style.Gray.Render(g.Sub.SubscriptionID))
			out(a.terminal.Usage(g.Sub.Traffic) + style.Gray.Render(" "+a.terminal.Sep()+" updated "+style.Since(g.Sub.UpdatedAt)))
			a.warn(g.Sub.Warning)
		}

		rows = rows[:0]
		nameW, infoW := 0, 0
		for _, n := range g.Nodes {
			name := a.clean(n.Name)
			info := domain.ServerAddress(a.clean(n.Server), n.Port) + " " + a.terminal.Sep() + " " + n.Protocol
			rows = append(rows, struct{ name, info string }{name, info})
			nameW = max(nameW, lipgloss.Width(name))
			infoW = max(infoW, lipgloss.Width(info))
		}
		for j, n := range g.Nodes {
			name := style.Pad(rows[j].name, nameW)
			info := style.Gray.Render(style.Pad(rows[j].info, infoW))
			id := style.Gray.Render(style.Pad(shortID(n.NodeID), 8))
			prefix := branch
			if j == len(g.Nodes)-1 {
				prefix = last
			}

			line := prefix + name + "  " + info + "  " + id
			if n.Probed {
				line += "  " + latency(*n)
			}
			out(line)
		}
	}
}
