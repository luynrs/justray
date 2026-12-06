package tui

import (
	"errors"
	"slices"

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
	act := func() error { return m.client.Disconnect(m.watch) }
	ref := r.Node.Ref()
	if !m.connected() || m.snapshot.Status.NodeRef != ref {
		act = func() error { return m.await(m.client.Connect(m.watch, ref, nil), ref, true) }
	}
	return action(true, m.start, act)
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
	if row.Node == nil {
		return action(false, m.start, func() error {
			return m.client.Probe(m.watch, row.Sub.SubscriptionID, "")
		})
	}
	if m.live && row.Node.Probing {
		return nil
	}
	m.err = ""
	ref := row.Node.Ref()
	return action(false, nil, func() error {
		if err := request(m.start, func() error {
			return m.client.Probe(m.watch, ref.SubscriptionID, ref.NodeID)
		}); err != nil {
			return err
		}
		snapshot, err := m.client.Snapshot(m.watch)
		if err != nil {
			return err
		}
		for _, node := range snapshot.Nodes {
			if node.Ref() == ref && node.Latency() == "failed" && node.Error != "" {
				return errors.New(node.Error)
			}
		}
		return nil
	})
}

func (m *Model) refresh() tea.Cmd {
	row, ok := m.list.At(m.cursor)
	if !ok || !row.Sub.Refreshable {
		return nil
	}
	return action(false, m.start, func() error { return m.client.RefreshSubscriptions(m.watch, row.Sub.SubscriptionID) })
}

func (m *Model) reorder(dir int) tea.Cmd {
	r, ok := m.list.At(m.cursor)
	if !ok || r.Kind != tree.Header {
		return nil
	}
	id := r.Sub.SubscriptionID
	i := slices.IndexFunc(m.snapshot.Subscriptions, func(sub ipc.Subscription) bool { return sub.SubscriptionID == id })
	j := i + dir
	if i < 0 || j < 0 || j >= len(m.snapshot.Subscriptions) {
		return nil
	}
	return action(false, m.start, func() error { return m.client.MoveSubscription(m.watch, id, dir) })
}

func (m *Model) setTun(enable bool) tea.Cmd {
	if m.connecting || m.snapshot.Settings.Port == 0 {
		return nil
	}
	m.err = ""
	m.connecting = true
	ref := m.snapshot.Status.NodeRef
	return action(true, m.start, func() error {
		return m.await(m.client.SetTun(m.watch, enable), ref, enable)
	})
}

func (m *Model) await(err error, ref domain.NodeRef, tun bool) error {
	if errors.Is(err, ipc.ErrElevate) {
		_, err = m.client.AwaitConnection(m.watch, ref, &tun)
	}
	return err
}
