package tui

import (
	"errors"

	tea "charm.land/bubbletea/v2"

	"github.com/luynrs/justray/internal/client/tui/tree"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func (m *Model) activate(r tree.Row) tea.Cmd {
	if r.Kind == tree.Header {
		return action(false, nil, func() error { return m.client.SetCollapsed(m.watch, r.Sub.SubscriptionID, nil) })
	}
	if m.connecting {
		return nil
	}
	m.err = ""

	m.connecting = true
	ref := r.Node.Ref()
	if m.connected() && m.snapshot.Status.NodeRef == ref {
		return action(true, m.start, func() error {
			_, err := m.client.Disconnect(m.watch)
			return err
		})
	}
	return action(true, m.start, func() error { return m.awaitTun(m.client.Connect(m.watch, ref, nil), ref) })
}

func (m *Model) fold(collapsed bool) tea.Cmd {
	row, ok := m.list.At(m.cursor)
	if !ok {
		return nil
	}
	if collapsed && row.Kind == tree.Node {
		for m.list.Rows[m.list.Selectable[m.cursor]].Kind == tree.Node {
			m.cursor--
		}
		m.cursor, m.scroll = m.list.Reveal(m.cursor, m.scroll, m.height())
	}
	return action(false, nil, func() error { return m.client.SetCollapsed(m.watch, row.Sub.SubscriptionID, &collapsed) })
}

func (m *Model) probe() tea.Cmd {
	row, ok := m.list.At(m.cursor)
	if !ok {
		return nil
	}
	var nodeID string
	if row.Node != nil {
		if m.offline == nil && row.Node.Probing {
			return nil
		}
		m.err = ""
		nodeID = row.Node.NodeID
	}
	return action(false, m.start, func() error { return m.client.Probe(m.watch, row.Sub.SubscriptionID, nodeID) })
}

func (m *Model) refresh() tea.Cmd {
	row, ok := m.list.At(m.cursor)
	if !ok || !row.Sub.Refreshable {
		return nil
	}
	return action(false, m.start, func() error { return m.client.RefreshSubscriptions(m.watch, row.Sub.SubscriptionID) })
}

func (m *Model) reorder(dir int) tea.Cmd {
	row, ok := m.list.At(m.cursor)
	if !ok || row.Kind != tree.Header {
		return nil
	}
	return action(false, m.start, func() error { return m.client.MoveSubscription(m.watch, row.Sub.SubscriptionID, dir) })
}

func (m *Model) setTun(enable bool) tea.Cmd {
	if m.connecting || m.snapshot.Settings.Port == 0 {
		return nil
	}
	m.err = ""
	m.connecting = true
	ref := m.snapshot.Status.NodeRef
	return action(true, m.start, func() error {
		return m.awaitTun(m.client.SetTun(m.watch, enable), ref)
	})
}

func (m *Model) awaitTun(err error, ref domain.NodeRef) error {
	if errors.Is(err, ipc.ErrElevate) {
		_, err = m.client.AwaitTun(m.watch, ref)
	}
	return err
}
