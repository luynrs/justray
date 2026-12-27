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

func subIndex(subscriptions []store.Subscription, id string) (int, error) {
	for i, sub := range subscriptions {
		if sub.ID == id {
			return i, nil
		}
	}
	return -1, fmt.Errorf("subscription not found: %s", id)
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
	addedID := ""
	if sub.URL == "" {
		addedID = sub.Nodes[0].ID
	}
	err = c.update(ctx, func(context.Context) error {
		next := c.editableState()
		if sub.URL == "" {
			i, err := subIndex(next.Subscriptions, domain.DefaultSubscriptionID)
			if err != nil {
				i = len(next.Subscriptions)
				next.Subscriptions = append(next.Subscriptions, store.Subscription{ID: domain.DefaultSubscriptionID, Name: domain.DefaultSubscriptionName})
			}
			next.Subscriptions[i].Nodes = slices.Concat(next.Subscriptions[i].Nodes, sub.Nodes)
			sub = next.Subscriptions[i]
		} else {
			sub.ID = newID(4)
			for slices.ContainsFunc(next.Subscriptions, func(s store.Subscription) bool { return s.ID == sub.ID }) {
				sub.ID = newID(4)
			}
			next.Subscriptions = append(next.Subscriptions, sub)
		}
		return c.commitSubscription(next, sub.ID, nil)
	})
	if err != nil {
		return ipc.Subscription{}, err
	}
	view := subView(sub, false)
	view.AddedNodeID = addedID
	return view, nil
}

func assign(prev, next []domain.Node, subID string) []domain.NodeRef {
	type nodeKey struct{ config, name string }
	// pass 1 matches exact config and name; "" marks a consumed prev entry.
	prevConfigs := make([]string, len(prev))
	prevByName := make(map[nodeKey][]int, len(prev))
	for i, node := range prev {
		prevConfigs[i] = outbound.ConfigKey(node)
		key := nodeKey{prevConfigs[i], node.Name}
		prevByName[key] = append(prevByName[key], i)
	}

	nextByConfig := make(map[string][]int)
	for i := range next {
		key := nodeKey{outbound.ConfigKey(next[i]), next[i].Name}
		if matches := prevByName[key]; len(matches) > 0 {
			next[i].ID, prevConfigs[matches[0]], prevByName[key] = prev[matches[0]].ID, "", matches[1:]
		} else {
			nextByConfig[key.config] = append(nextByConfig[key.config], i)
		}
	}

	type profile struct {
		protocol      domain.Proto
		server        string
		port          int
		network, name string
	}
	profileKey := func(n domain.Node) profile {
		return profile{n.Protocol, strings.ToLower(n.Server), n.Port, cmp.Or(n.Transport.Network, "tcp"), n.Name}
	}
	// pass 2 matches remaining next nodes by config key and marks unmatched prev nodes stale.
	var stale []domain.NodeRef
	staleIDsByProfile := make(map[profile][]string)
	for i, config := range prevConfigs {
		if config == "" {
			continue
		}
		if matches := nextByConfig[config]; len(matches) > 0 {
			next[matches[0]].ID, nextByConfig[config] = prev[i].ID, matches[1:]
			continue
		}
		k := profileKey(prev[i])
		staleIDsByProfile[k] = append(staleIDsByProfile[k], prev[i].ID)
		// profile-reused IDs stay stale because their config changed.
		stale = append(stale, domain.NodeRef{SubscriptionID: subID, NodeID: prev[i].ID})
	}

	// pass 3 reuses a stale ID only when both sides have one node with the same profile.
	nextByProfile := make(map[profile][]int)
	for _, indices := range nextByConfig {
		for _, i := range indices {
			k := profileKey(next[i])
			nextByProfile[k] = append(nextByProfile[k], i)
		}
	}
	for k, indices := range nextByProfile {
		if ids := staleIDsByProfile[k]; len(ids) == 1 && len(indices) == 1 {
			next[indices[0]].ID = ids[0]
		} else {
			for _, i := range indices {
				next[i].ID = newID(16)
			}
		}
	}
	return stale
}

func (c *Core) RemoveSubscription(ctx context.Context, id string) error {
	return c.change(ctx, func(ctx context.Context) error {
		next := c.editableState()
		i, err := subIndex(next.Subscriptions, id)
		if err != nil {
			return err
		}
		return c.removeSubscription(ctx, next, i)
	})
}

func (c *Core) removeSubscription(ctx context.Context, next store.State, i int) error {
	sub := next.Subscriptions[i]
	stale := make([]domain.NodeRef, len(sub.Nodes))
	for i, node := range sub.Nodes {
		stale[i] = domain.NodeRef{SubscriptionID: sub.ID, NodeID: node.ID}
	}
	next.Subscriptions = slices.Delete(next.Subscriptions, i, i+1)
	return c.updateSubscription(ctx, next, sub.ID, nil, stale...)
}

func (c *Core) RemoveNode(ctx context.Context, ref domain.NodeRef) error {
	if ref.NodeID == "" {
		return errors.New("missing node ID")
	}
	return c.change(ctx, func(ctx context.Context) error {
		next := c.editableState()
		match := func(n domain.Node) bool { return n.ID == ref.NodeID }
		for i, sub := range next.Subscriptions {
			if sub.URL != "" || ref.SubscriptionID != "" && sub.ID != ref.SubscriptionID {
				continue
			}
			j := slices.IndexFunc(sub.Nodes, match)
			if j < 0 {
				continue
			}
			if len(sub.Nodes) == 1 {
				return c.removeSubscription(ctx, next, i)
			}
			if slices.ContainsFunc(sub.Nodes[j+1:], match) {
				return fmt.Errorf("ambiguous node ID: %s", ref.NodeID)
			}
			sub.Nodes = slices.Concat(sub.Nodes[:j], sub.Nodes[j+1:])
			next.Subscriptions[i] = sub
			ref.SubscriptionID = sub.ID
			return c.updateSubscription(ctx, next, sub.ID, sub.Nodes, ref)
		}
		return fmt.Errorf("node not found: %s", ref.NodeID)
	})
}

func (c *Core) updateSubscription(ctx context.Context, state store.State, subID string, nodes []domain.Node, stale ...domain.NodeRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	save := func() error { return c.commitSubscription(state, subID, stale) }
	if state.Selected.SubscriptionID != subID {
		return save()
	}
	i := slices.IndexFunc(nodes, func(n domain.Node) bool { return n.ID == state.Selected.NodeID })
	if i < 0 {
		state.Selected, state.Connected = domain.NodeRef{}, false
		if err := save(); err != nil {
			return err
		}
		return c.disconnect()
	}
	if slices.Contains(stale, state.Selected) && c.conn.Status().Connected {
		return c.applyConnection(ctx, &state, false, save)
	}
	if err := save(); err != nil {
		return err
	}
	c.conn.Rename(state.Selected, nodes[i].Name)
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
	list := c.state.Subscriptions
	i, err := subIndex(list, id)
	if err != nil {
		return err
	}
	next := slices.Clone(list)
	if !edit(next, i) {
		return nil
	}
	err = c.writeLocked(ctx, func(context.Context) error { return c.store.SaveLayout(next) })
	if err == nil {
		c.state.Subscriptions = next
	}
	c.publishLocked()
	return err
}
