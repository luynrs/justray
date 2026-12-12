package cli

import (
	"encoding/json"
	"errors"
	"fmt"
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
	Short:   "Manage subscriptions",
	GroupID: cmdGroup,
}

var subAddCmd = &cobra.Command{
	Use:   "add <url>",
	Short: "Add a subscription",
	Args:  cobra.ExactArgs(1),
}

func (a *app) add(cmd *cobra.Command, args []string) error {
	if snapshot, err := a.client.Snapshot(cmd.Context()); err == nil {
		a.style(snapshot.Settings)
	}
	stop := a.spin("Fetching subscription")
	sub, err := a.client.AddSubscription(cmd.Context(), args[0])
	stop()
	if err != nil {
		return err
	}
	if sub.Refreshable {
		a.done("Added " + a.clean(sub.Name))
		fields([2]string{"ID", sub.SubscriptionID}, [2]string{"Nodes", strconv.Itoa(sub.NodeCount)}, [2]string{"Traffic", a.terminal.Usage(sub.Traffic)})
		if sub.Warning != "" {
			out(style.Yellow.Render("Warning: " + a.clean(sub.Warning)))
		}
	} else {
		a.done("Added node to " + a.clean(sub.Name))
		fields([2]string{"ID", sub.SubscriptionID}, [2]string{"Nodes", strconv.Itoa(sub.NodeCount)})
	}
	return nil
}

var subRemoveCmd = &cobra.Command{
	Use:   "remove <id | name>",
	Short: "Remove a subscription",
	Args:  cobra.ExactArgs(1),
}

func (a *app) remove(cmd *cobra.Command, args []string) error {
	snapshot, err := a.client.Snapshot(cmd.Context())
	if err != nil {
		return err
	}
	a.style(snapshot.Settings)
	sub, subErr := match(a.terminal, args[0], "subscription", snapshot.Subscriptions, func(s ipc.Subscription) (string, string) { return s.SubscriptionID, s.Name }, false)
	if subErr == nil {
		name := a.clean(sub.Name)
		stop := a.spin("Removing " + name)
		err = a.client.RemoveSubscription(cmd.Context(), sub.SubscriptionID)
		stop()
		if err != nil {
			return err
		}
		a.done("Removed " + name)
		return nil
	}
	if !errors.Is(subErr, errNotFound) {
		return subErr
	}

	manual := make(map[string]bool, len(snapshot.Subscriptions))
	for _, sub := range snapshot.Subscriptions {
		manual[sub.SubscriptionID] = !sub.Refreshable
	}
	manualNodes := slices.DeleteFunc(snapshot.Nodes, func(node ipc.Node) bool { return !manual[node.SubscriptionID] })
	node, nodeErr := match(a.terminal, args[0], "node", manualNodes, func(n ipc.Node) (string, string) { return n.NodeID, n.Name }, false)
	if nodeErr == nil {
		stop := a.spin("Removing " + a.clean(node.Name))
		removeErr := a.client.RemoveNode(cmd.Context(), node.Ref())
		stop()
		if removeErr != nil {
			return removeErr
		}
		a.done("Removed " + a.clean(node.Name))
		return nil
	}
	if !errors.Is(nodeErr, errNotFound) {
		return nodeErr
	}
	return subErr
}

var subRefreshCmd = &cobra.Command{
	Use:   "refresh [id | name]",
	Short: "Refresh subscriptions",
	Args:  cobra.MaximumNArgs(1),
}

func (a *app) refresh(cmd *cobra.Command, args []string) error {
	snapshot, err := a.client.Snapshot(cmd.Context())
	if err != nil {
		return err
	}
	a.style(snapshot.Settings)
	if len(args) == 0 && len(snapshot.Subscriptions) == 0 {
		out(style.Gray.Render("No subscriptions yet. Add one: " + cmd.Parent().CommandPath() + " add <url>"))
		return nil
	}
	subID, name := "", "subscriptions"
	if len(args) > 0 {
		sub, err := match(a.terminal, args[0], "subscription", snapshot.Subscriptions, func(sub ipc.Subscription) (string, string) { return sub.SubscriptionID, sub.Name }, false)
		if err != nil {
			return err
		}
		if !sub.Refreshable {
			return fmt.Errorf("subscription cannot be refreshed: %s", sub.Name)
		}
		subID, name = sub.SubscriptionID, a.clean(sub.Name)
	}
	stop := a.spin("Refreshing " + name)
	err = a.client.RefreshSubscriptions(cmd.Context(), subID)
	stop()
	if subID != "" {
		if err != nil {
			return err
		}
		a.done("Refreshed " + name)
	}
	if refreshed, snapshotErr := a.client.Snapshot(cmd.Context()); snapshotErr == nil {
		for _, sub := range refreshed.Subscriptions {
			if subID != "" && sub.SubscriptionID != subID {
				continue
			}
			if subID != "" {
				fields([2]string{"ID", sub.SubscriptionID}, [2]string{"Nodes", strconv.Itoa(sub.NodeCount)}, [2]string{"Traffic", a.terminal.Usage(sub.Traffic)})
			}
			if sub.Warning != "" {
				msg := a.clean(sub.Warning)
				if subID == "" {
					msg = a.clean(sub.Name) + ": " + msg
				}
				out(style.Yellow.Render("Warning: " + msg))
			}
		}
	}
	if err == nil && subID == "" {
		a.done("Refreshed all subscriptions")
	}
	return err
}

var subListCmd = &cobra.Command{
	Use:   "list",
	Short: "List subscriptions and their nodes",
	Args:  cobra.NoArgs,
}

func (a *app) list(cmd *cobra.Command, args []string) error {
	snapshot, err := a.client.Snapshot(cmd.Context())
	if err != nil {
		return err
	}
	a.style(snapshot.Settings)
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
			ID      string          `json:"id"`
			Name    string          `json:"name"`
			Traffic *domain.Traffic `json:"traffic,omitempty"`
			Warning string          `json:"warning,omitempty"`
			Nodes   []nodeOut       `json:"nodes"`
		}
		groups := tree.Groups(subs, snapshot.Nodes)
		result := make([]subOut, len(groups))
		for i, g := range groups {
			nodes := make([]nodeOut, len(g.Nodes))
			for j, n := range g.Nodes {
				nodes[j] = nodeOut{n.NodeID, n.Name, n.Protocol, n.Server, n.Port, n.Probed, n.Alive, n.Duration, n.Failure, n.Error}
			}
			s := subOut{ID: g.Sub.SubscriptionID, Name: g.Sub.Name, Warning: g.Sub.Warning, Nodes: nodes}
			if tr := g.Sub.Traffic; tr.TotalBytes > 0 || tr.UploadBytes > 0 || tr.DownloadBytes > 0 || !tr.ExpiresAt.IsZero() {
				s.Traffic = &tr
			}
			result[i] = s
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
			if g.Sub.Warning != "" {
				out(style.Yellow.Render("Warning: " + a.clean(g.Sub.Warning)))
			}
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
				color := style.Red
				if n.Alive {
					color = style.Green
				}
				line += "  " + color.Render(n.Latency())
			}
			out(line)
		}
	}
}
