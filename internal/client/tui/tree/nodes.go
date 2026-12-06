package tree

import (
	"fmt"
	"slices"
	"strings"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func (d Data) Render(r Row, selected bool, width int) string {
	bar := "  "
	if selected {
		bar = style.Cyan.Render(d.Terminal.Bar())
	}

	switch r.Kind {
	case Gap:
		return ""
	case Meta:
		return bar + style.Flush("  "+d.Terminal.Usage(r.Sub.Traffic), d.meta(*r.Sub), width-2)
	case Header:
		return bar + d.header(*r.Sub, slices.Contains(d.Collapsed, r.Sub.SubscriptionID), selected)
	}
	return bar + style.Flush(d.node(*r.Node, selected), d.info(*r.Node), width-2)
}

func (d Data) header(s ipc.Subscription, collapsed, selected bool) string {
	arrow := d.Terminal.Arrow(collapsed)
	clean := d.Terminal.Sanitize(s.Name, d.Emoji)
	if selected {
		return style.Cyan.Bold(true).Render(arrow + " " + clean)
	}
	return arrow + " " + style.Bold.Render(clean)
}

func (d Data) meta(s ipc.Subscription) string {
	plural := "s"
	if s.NodeCount == 1 {
		plural = ""
	}
	prefix := fmt.Sprintf("%d node%s %s ", s.NodeCount, plural, d.Terminal.Sep())
	switch {
	case d.Live && s.Refreshing:
		return style.Gray.Render(prefix+"refreshing ") + style.Yellow.Render(d.Spinner)
	case !s.UpdatedAt.IsZero():
		return style.Gray.Render(prefix + "updated " + style.Since(s.UpdatedAt))
	}
	return style.Gray.Render(prefix + "never updated")
}

func (d Data) node(n ipc.Node, selected bool) string {
	name := d.Terminal.Sanitize(n.Name, d.Emoji)
	if selected {
		name = style.Cyan.Render(name)
	}
	active := d.active(n)
	line := "  " + d.dot(n, active) + " " + name
	if lat := n.Latency(); lat != "" {
		latStyle := style.Gray
		if active && !n.Alive {
			latStyle = style.Red
		}
		line += " " + latStyle.Render(lat)
	}
	return line
}

func (d Data) info(node ipc.Node) string {
	var parts []string
	if d.Details.Address == "on" && node.Server != "" {
		parts = append(parts, domain.ServerAddress(d.Terminal.Sanitize(node.Server, true), node.Port))
	}
	if d.Details.Transport == "on" && node.Transport != "" {
		parts = append(parts, d.Terminal.Sanitize(node.Transport, true))
	}
	if d.Details.Protocol == "on" && node.Protocol != "" {
		parts = append(parts, d.Terminal.Sanitize(node.Protocol, true))
	}
	if len(parts) == 0 {
		return ""
	}
	return style.Gray.Render(strings.Join(parts, " "+d.Terminal.Sep()+" "))
}

func (d Data) dot(n ipc.Node, active bool) string {
	switch {
	case d.Live && n.Probing:
		return style.Yellow.Render(d.Spinner)
	case active:
		return style.Green.Render(d.Terminal.Dot(true))
	case !n.Probed:
		return style.Gray.Render(d.Terminal.Dot(false))
	case n.Alive:
		return style.Green.Render(d.Terminal.Dot(false))
	}
	return style.Red.Render(d.Terminal.Dot(false))
}
