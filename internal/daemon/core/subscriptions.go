package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
)

func newID(size int) string {
	var random [16]byte
	rand.Read(random[:size])
	return hex.EncodeToString(random[:size])
}

func (c *Core) subIndex(id string) int {
	return slices.IndexFunc(c.state.Subscriptions, func(sub store.Subscription) bool { return sub.ID == id })
}

func (c *Core) AddSubscription(ctx context.Context, rawURL string) (ipc.Subscription, error) {
	ctx, cancel := c.operationContext(ctx)
	defer cancel()
	sub, err := c.subs.Import(ctx, rawURL)
	if err != nil {
		return ipc.Subscription{}, err
	}
	for i := range sub.Nodes {
		sub.Nodes[i].ID = newID(16)
	}
	var nodeID string
	err = c.update(ctx, func(ctx context.Context) error {
		if sub.URL == "" {
			nodeID = sub.Nodes[0].ID
			sub.ID, sub.Name = domain.DefaultSubscriptionID, domain.DefaultSubscriptionName
			if i := c.subIndex(sub.ID); i >= 0 {
				nodes := sub.Nodes
				sub = c.state.Subscriptions[i]
				sub.Nodes = slices.Concat(sub.Nodes, nodes)
			}
		} else {
			sub.ID = newID(4)
			for c.subIndex(sub.ID) >= 0 {
				sub.ID = newID(4)
			}
		}
		return c.updateSubscription(ctx, sub)
	})
	if err != nil {
		return ipc.Subscription{}, err
	}
	added := subView(sub, false)
	added.AddedNodeID = nodeID
	return added, nil
}

func assignNodeIDs(prev, next []domain.Node, subID string) []domain.NodeRef {
	type nodeKey struct{ config, name string }
	// Reserve exact matches before assigning IDs to renamed nodes.
	configs := make([]string, len(prev))
	exact := make(map[nodeKey][]int, len(prev))
	for i, node := range prev {
		configs[i] = outbound.ConfigKey(node)
		key := nodeKey{configs[i], node.Name}
		exact[key] = append(exact[key], i)
	}

	pending := make(map[string][]*domain.Node)
	for i := range next {
		key := nodeKey{outbound.ConfigKey(next[i]), next[i].Name}
		if matches := exact[key]; len(matches) > 0 {
			next[i].ID = prev[matches[0]].ID
			configs[matches[0]], exact[key] = "", matches[1:]
		} else {
			pending[key.config] = append(pending[key.config], &next[i])
		}
	}

	type profile struct {
		protocol              domain.Proto
		server, network, name string
		port                  int
	}
	profileOf := func(n *domain.Node) profile {
		return profile{n.Protocol, strings.ToLower(n.Server), cmp.Or(n.Transport.Network, "tcp"), n.Name, n.Port}
	}
	var stale []domain.NodeRef
	oldIDs := make(map[profile][]string)
	for i, config := range configs {
		if config == "" {
			continue
		}
		if matches := pending[config]; len(matches) > 0 {
			matches[0].ID, pending[config] = prev[i].ID, matches[1:]
			continue
		}
		k := profileOf(&prev[i])
		oldIDs[k] = append(oldIDs[k], prev[i].ID)
		stale = append(stale, domain.NodeRef{SubscriptionID: subID, NodeID: prev[i].ID})
	}

	// Only a unique profile can keep its ID after a config change. Probes stay stale.
	byProfile := make(map[profile][]*domain.Node)
	for _, nodes := range pending {
		for _, node := range nodes {
			k := profileOf(node)
			byProfile[k] = append(byProfile[k], node)
		}
	}
	for k, nodes := range byProfile {
		if ids := oldIDs[k]; len(ids) == 1 && len(nodes) == 1 {
			nodes[0].ID = ids[0]
			continue
		}
		for _, node := range nodes {
			node.ID = newID(16)
		}
	}
	return stale
}

func (c *Core) RemoveSubscription(ctx context.Context, id string) error {
	return c.change(ctx, func(context.Context) error {
		i := c.subIndex(id)
		if i < 0 {
			return fmt.Errorf("subscription not found: %s", id)
		}
		return c.removeSubscription(i)
	})
}

func (c *Core) removeSubscription(i int) error {
	list := c.state.Subscriptions
	sub, session := list[i], c.state.Session
	selected := session.Selected.SubscriptionID == sub.ID
	if selected {
		session.Selected, session.Connected = domain.NodeRef{}, false
	}
	if err := c.store.DeleteSubscription(session, sub.ID); err != nil {
		return err
	}
	c.stMu.Lock()
	c.state.Session = session
	c.state.Subscriptions = slices.Concat(list[:i], list[i+1:])
	if call := c.refreshes[sub.ID]; call != nil {
		call.cancel()
		delete(c.refreshes, sub.ID)
	}
	for _, node := range sub.Nodes {
		c.forgetProbeLocked(domain.NodeRef{SubscriptionID: sub.ID, NodeID: node.ID})
	}
	c.stMu.Unlock()
	if selected {
		return c.disconnect()
	}
	return nil
}

func (c *Core) RemoveNode(ctx context.Context, ref domain.NodeRef) error {
	if ref.NodeID == "" {
		return errors.New("missing node ID")
	}
	return c.change(ctx, func(ctx context.Context) error {
		match := func(n domain.Node) bool { return n.ID == ref.NodeID }
		for i, sub := range c.state.Subscriptions {
			if sub.URL != "" || ref.SubscriptionID != "" && sub.ID != ref.SubscriptionID {
				continue
			}
			j := slices.IndexFunc(sub.Nodes, match)
			if j < 0 {
				continue
			}
			if slices.ContainsFunc(sub.Nodes[j+1:], match) {
				return fmt.Errorf("ambiguous node ID: %s", ref.NodeID)
			}
			if len(sub.Nodes) == 1 {
				return c.removeSubscription(i)
			}
			sub.Nodes = slices.Concat(sub.Nodes[:j], sub.Nodes[j+1:])
			ref.SubscriptionID = sub.ID
			return c.updateSubscription(ctx, sub, ref)
		}
		return fmt.Errorf("node not found: %s", ref.NodeID)
	})
}

func (c *Core) updateSubscription(ctx context.Context, sub store.Subscription, stale ...domain.NodeRef) error {
	next := c.state
	if i := c.subIndex(sub.ID); i >= 0 {
		prev := next.Subscriptions[i]
		if sub.URL != "" {
			stale = assignNodeIDs(prev.Nodes, sub.Nodes, sub.ID)
		}
		sub.Collapsed = prev.Collapsed
		next.Subscriptions = slices.Clone(next.Subscriptions)
		next.Subscriptions[i] = sub
	} else {
		next.Subscriptions = append(slices.Clip(next.Subscriptions), sub)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	save := func(session store.Session) error {
		if err := c.store.SaveSubscriptions(session, sub); err != nil {
			return err
		}
		c.stMu.Lock()
		defer c.stMu.Unlock()
		for _, ref := range stale {
			c.forgetProbeLocked(ref)
		}
		c.state.Session, c.state.Subscriptions = session, next.Subscriptions
		return nil
	}
	if next.Selected.SubscriptionID != sub.ID {
		return save(next.Session)
	}
	nodeIndex := slices.IndexFunc(sub.Nodes, func(n domain.Node) bool { return n.ID == next.Selected.NodeID })
	if nodeIndex < 0 {
		next.Selected, next.Connected = domain.NodeRef{}, false
	} else if slices.Contains(stale, next.Selected) && c.conn.Status().Connected {
		return c.applyConnection(ctx, next, false, save)
	}
	if err := save(next.Session); err != nil {
		return err
	}
	if nodeIndex < 0 {
		return c.disconnect()
	}
	c.conn.Rename(next.Selected, sub.Nodes[nodeIndex].Name)
	return nil
}

func (c *Core) MoveSubscription(ctx context.Context, id string, dir int) error {
	return c.editLayout(ctx, id, func(list []store.Subscription, i int) bool {
		return domain.Reorder(list, i, dir)
	})
}

func (c *Core) SetCollapsed(ctx context.Context, id string, collapsed *bool) error {
	return c.editLayout(ctx, id, func(list []store.Subscription, i int) bool {
		if collapsed != nil && list[i].Collapsed == *collapsed {
			return false
		}
		list[i].Collapsed = !list[i].Collapsed
		return true
	})
}

func (c *Core) editLayout(ctx context.Context, id string, edit func([]store.Subscription, int) bool) error {
	ctx, cancel := c.operationContext(ctx)
	defer cancel()
	c.stMu.Lock()
	defer c.stMu.Unlock()
	if err := c.waitWriterLocked(ctx); err != nil {
		return err
	}
	i := c.subIndex(id)
	if i < 0 {
		return fmt.Errorf("subscription not found: %s", id)
	}
	next := slices.Clone(c.state.Subscriptions)
	if !edit(next, i) {
		return nil
	}
	defer c.publishLocked()
	if err := c.writeLocked(ctx, func(context.Context) error { return c.store.SaveLayout(next) }); err != nil {
		return err
	}
	c.state.Subscriptions = next
	return nil
}
