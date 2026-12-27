package core

import (
	"slices"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
)

func (c *Core) Snapshot() ipc.Snapshot {
	return clone(*c.snapshot.Load())
}

// only the selected node is needed for status and resume
func (c *Core) Current() ipc.Snapshot {
	s := c.snapshot.Load()
	current := ipc.Snapshot{Status: s.Status, Selected: s.Selected, Settings: s.Settings.Clone()}
	if s.Selected.NodeID != "" {
		for i := range s.Nodes {
			if s.Nodes[i].Ref() == s.Selected {
				current.Nodes = []ipc.Node{s.Nodes[i]}
				break
			}
		}
	}
	return current
}

func (c *Core) Watch() (ipc.Snapshot, <-chan ipc.Snapshot, func()) {
	ch := make(chan ipc.Snapshot, 1)
	c.stMu.Lock()
	c.watchers[ch] = struct{}{}
	initial := c.snapshot.Load()
	c.stMu.Unlock()
	return clone(*initial), ch, func() {
		c.stMu.Lock()
		delete(c.watchers, ch)
		c.stMu.Unlock()
	}
}

func (c *Core) publish() {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	c.publishLocked()
}

func (c *Core) publishLocked() {
	state := c.state
	var status ipc.Status
	if call := c.changing; call != nil {
		state, status = call.prevState, call.prevStatus
	} else {
		status = c.conn.Status()
	}
	if !status.Connected {
		status.Port = state.Settings.Port
		status.Tun = state.Mode == store.Tun
	}
	subs := make([]ipc.Subscription, len(state.Subscriptions))
	count := 0
	for i, sub := range state.Subscriptions {
		subs[i] = subView(sub, c.refreshes[sub.ID] != nil)
		count += len(sub.Nodes)
	}
	c.notifyLocked(&ipc.Snapshot{
		Settings:      state.Settings,
		Subscriptions: subs,
		Nodes:         c.nodes(state.Subscriptions, count),
		Status:        status,
		Selected:      state.Selected,
	})
}

func (c *Core) notifyLocked(snapshot *ipc.Snapshot) {
	c.snapshot.Store(snapshot)
	for ch := range c.watchers {
		select {
		case <-ch:
		default:
		}
		ch <- clone(*snapshot)
	}
}

func (c *Core) nodes(subscriptions []store.Subscription, count int) []ipc.Node {
	out := make([]ipc.Node, 0, count)
	for _, sub := range subscriptions {
		for i := range sub.Nodes {
			node := &sub.Nodes[i]
			ref := domain.NodeRef{SubscriptionID: sub.ID, NodeID: node.ID}
			probing := c.probing[ref]
			item := ipc.Node{
				NodeID:         node.ID,
				Name:           node.Name,
				Protocol:       outbound.ProtocolName(*node),
				Transport:      node.Transport.Network,
				Server:         node.Server,
				Port:           node.Port,
				SubscriptionID: sub.ID,
				Probing:        probing != nil && probing.batch.ctx.Err() == nil,
			}
			if result, ok := c.probes[ref]; ok {
				item.Probed, item.Alive, item.Duration = true, result.Alive, result.Duration
				item.Failure, item.Error = result.Failure, result.Error
			}
			out = append(out, item)
		}
	}
	return out
}

func clone(snapshot ipc.Snapshot) ipc.Snapshot {
	snapshot.Settings = snapshot.Settings.Clone()
	snapshot.Subscriptions = slices.Clone(snapshot.Subscriptions)
	snapshot.Nodes = slices.Clone(snapshot.Nodes)
	return snapshot
}

func subView(sub store.Subscription, refreshing bool) ipc.Subscription {
	return ipc.Subscription{
		SubscriptionID: sub.ID, Name: sub.Name, NodeCount: len(sub.Nodes),
		UpdatedAt: sub.UpdatedAt, Traffic: sub.Traffic,
		Refreshable: sub.URL != "", Refreshing: refreshing, Collapsed: sub.Collapsed, Warning: sub.Warning,
	}
}
