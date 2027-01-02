package tree

import (
	"slices"
	"strings"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

type Kind int

const (
	Header Kind = iota
	Node
	Gap
	Meta
)

type Row struct {
	Kind Kind
	Sub  *ipc.Subscription
	Node *ipc.Node
}

func (r Row) Removable() bool {
	return r.Kind == Header || r.Kind == Node && r.Sub.SubscriptionID == domain.DefaultSubscriptionID && !r.Sub.Refreshable
}

type Data struct {
	Status   ipc.Status
	Live     bool
	Terminal style.Terminal
	Emoji    bool
	Spinner  string
	Details  domain.Details
}

func (d Data) active(n ipc.Node) bool {
	return d.Live && d.Status.Connected && d.Status.NodeRef == n.Ref()
}

type Group struct {
	Sub   *ipc.Subscription
	Nodes []*ipc.Node
}

func Groups(subs []ipc.Subscription, nodes []ipc.Node) []Group {
	index := make(map[string][]*ipc.Node, len(subs))
	for i := range nodes {
		node := &nodes[i]
		index[node.SubscriptionID] = append(index[node.SubscriptionID], node)
	}
	groups := make([]Group, len(subs))
	for i := range subs {
		groups[i] = Group{Sub: &subs[i], Nodes: index[subs[i].SubscriptionID]}
	}
	return groups
}

type List struct {
	Rows       []Row
	Selectable []int
}

func (d Data) List(groups []Group, query string) List {
	query = strings.ToLower(strings.TrimSpace(query))
	var list List
	for _, group := range groups {
		sub := group.Sub
		filterNodes := query != "" && !strings.Contains(strings.ToLower(sub.Name), query)
		collapsed := query == "" && sub.Collapsed
		var nodes []Row
		for _, node := range group.Nodes {
			if collapsed && !d.active(*node) {
				continue
			}
			if filterNodes && !strings.Contains(strings.ToLower(node.Name+" "+node.Protocol+" "+node.Server), query) {
				continue
			}
			nodes = append(nodes, Row{Kind: Node, Sub: sub, Node: node})
		}
		if filterNodes && len(nodes) == 0 {
			continue
		}
		if len(list.Rows) > 0 {
			list.Rows = append(list.Rows, Row{Kind: Gap})
		}
		list.Selectable = append(list.Selectable, len(list.Rows))
		list.Rows = append(list.Rows, Row{Kind: Header, Sub: sub})
		if sub.Refreshable {
			list.Rows = append(list.Rows, Row{Kind: Meta, Sub: sub})
		}
		for _, row := range nodes {
			list.Selectable = append(list.Selectable, len(list.Rows))
			list.Rows = append(list.Rows, row)
		}
	}
	return list
}

func (l List) RowAtCursor(cursor int) int {
	if cursor >= 0 && cursor < len(l.Selectable) {
		return l.Selectable[cursor]
	}
	return -1
}

func (l List) At(cursor int) (Row, bool) {
	if row := l.RowAtCursor(cursor); row >= 0 {
		return l.Rows[row], true
	}
	return Row{}, false
}

// first match or -1
func (l List) Find(match func(Row) bool) int {
	return slices.IndexFunc(l.Selectable, func(row int) bool { return match(l.Rows[row]) })
}

func (l List) Clamp(cursor, scroll, height int) (int, int) {
	return min(max(cursor, 0), max(len(l.Selectable)-1, 0)), min(max(scroll, 0), max(len(l.Rows)-height, 0))
}

func (l List) Reveal(cursor, scroll, height int) (int, int) {
	if len(l.Selectable) == 0 {
		return 0, 0
	}
	cursor, scroll = l.Clamp(cursor, scroll, height)
	pos := l.Selectable[cursor]
	return cursor, min(max(scroll, pos-height+1), pos)
}

func (l List) CursorAtRow(row int) (int, bool) {
	if row < 0 || row >= len(l.Rows) {
		return 0, false
	}
	if l.Rows[row].Kind == Meta {
		row--
	}
	return slices.BinarySearch(l.Selectable, row)
}
