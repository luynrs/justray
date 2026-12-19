package cli

import (
	"encoding/json"
	"errors"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/tui/style"
)

var statusCmd = &cobra.Command{
	Use:     "status",
	Short:   "Show status",
	GroupID: cmdGroup,
	Args:    cobra.NoArgs,
}

func init() {
	statusCmd.Flags().Bool("json", false, "Output status as JSON")
}

func (a *app) status(cmd *cobra.Command, _ []string) error {
	snapshot, err := a.snapshot(cmd.Context())
	if err != nil {
		return err
	}
	st := snapshot.Status

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		type statusOut struct {
			Connected bool   `json:"connected"`
			Error     string `json:"error,omitempty"`
			Mode      string `json:"mode,omitempty"`
			Node      string `json:"node,omitempty"`
			Server    string `json:"server,omitempty"`
			Port      int    `json:"port,omitempty"`
			ProxyPort int    `json:"proxy_port,omitempty"`
			Protocol  string `json:"protocol,omitempty"`
			Uptime    int64  `json:"uptime,omitempty"`
			LastNode  string `json:"last_node,omitempty"`
		}
		result := statusOut{Connected: st.Connected, Error: st.Error}
		if st.Connected {
			n := lookup(st.NodeRef, snapshot.Nodes)
			result.Mode, result.Node = modeWord(st.Tun), st.NodeName
			result.Server, result.Port, result.Protocol = n.Server, n.Port, n.Protocol
			result.Uptime = int64(st.Uptime().Seconds())
			if !st.Tun && st.Port > 0 {
				result.ProxyPort = st.Port
			}
		} else if n := lookup(snapshot.Selected, snapshot.Nodes); n.NodeID != "" {
			result.LastNode = n.Name
		}
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			return err
		}
		if !st.Connected && st.Error != "" {
			return errors.New(st.Error)
		}
		return nil
	}

	if !st.Connected && st.Error != "" {
		return errors.New(st.Error)
	}
	a.headline(st)
	if st.Error != "" {
		out(style.Yellow.Render("Warning: " + a.clean(st.Error)))
	}

	if st.Connected {
		a.details(st, snapshot.Nodes)
		return nil
	}

	if ref := snapshot.Selected; ref.NodeID != "" {
		if node := lookup(ref, snapshot.Nodes); node.NodeID != "" {
			details := [][2]string{{"Last node", a.name(node.Name, node.NodeID)}}
			fields(append(details, a.fields(node)...)...)
		}
	}
	return nil
}
