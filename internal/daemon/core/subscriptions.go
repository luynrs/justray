package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/parser"
)

func subIndex(subs []store.Subscription, id string) (int, error) {
	for i, sub := range subs {
		if sub.ID == id {
			return i, nil
		}
	}
	return -1, fmt.Errorf("subscription not found: %s", id)
}

func (c *Core) AddSubscription(ctx context.Context, rawURL string) (ipc.Subscription, error) {
	ctx, cancel := c.context(ctx)
	defer cancel()
	sub, err := c.subs.Refresh(ctx, store.Subscription{ID: store.NewID(), URL: strings.TrimSpace(rawURL)})
	if err != nil {
		return ipc.Subscription{}, err
	}
	for i := range sub.Nodes {
		sub.Nodes[i].ID = store.NewNodeID()
	}
	if err := c.lockChange(ctx, true); err != nil {
		return ipc.Subscription{}, err
	}
	defer c.opMu.Unlock()
	next := c.current()
	if parser.IsLink(sub.URL) {
		i, err := subIndex(next.Subscriptions, "default")
		if err != nil {
			i = len(next.Subscriptions)
			next.Subscriptions = append(next.Subscriptions, store.Subscription{ID: "default", Name: "Default"})
		}
		next.Subscriptions[i].Nodes = slices.Concat(next.Subscriptions[i].Nodes, sub.Nodes)
		sub = next.Subscriptions[i]
	} else {
		next.Subscriptions = append(next.Subscriptions, sub)
	}
	if err := c.commit(next); err != nil {
		return ipc.Subscription{}, err
	}
	return subView(sub, false), nil
}

func assign(prev, next []domain.Node, subID string) []domain.NodeRef {
	type nodeMatch struct{ config, name string }
	byName := make(map[nodeMatch][]int, len(prev))
	configs := make([]string, len(prev))
	for i, node := range prev {
		configs[i] = outbound.ConfigKey(node)
		key := nodeMatch{configs[i], node.Name}
		byName[key] = append(byName[key], i)
	}

	unmatched := make(map[string][]int)
	for i := range next {
		key := nodeMatch{outbound.ConfigKey(next[i]), next[i].Name}
		if matches := byName[key]; len(matches) > 0 {
			next[i].ID = prev[matches[0]].ID
			configs[matches[0]] = ""
			byName[key] = matches[1:]
		} else {
			unmatched[key.config] = append(unmatched[key.config], i)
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
	var stale []domain.NodeRef
	prevIDs := make(map[profile][]string)
	for i, config := range configs {
		if config == "" {
			continue
		}
		if matches := unmatched[config]; len(matches) > 0 {
			next[matches[0]].ID = prev[i].ID
			unmatched[config] = matches[1:]
		} else {
			k := profileKey(prev[i])
			prevIDs[k] = append(prevIDs[k], prev[i].ID)
			stale = append(stale, domain.NodeRef{SubscriptionID: subID, NodeID: prev[i].ID})
		}
	}

	nextIndices := make(map[profile][]int)
	for _, indices := range unmatched {
		for _, i := range indices {
			k := profileKey(next[i])
			nextIndices[k] = append(nextIndices[k], i)
		}
	}
	for k, indices := range nextIndices {
		if ids := prevIDs[k]; len(ids) == 1 && len(indices) == 1 {
			next[indices[0]].ID = ids[0]
			continue
		}
		for _, i := range indices {
			next[i].ID = store.NewNodeID()
		}
	}
	return stale
}

func (c *Core) RemoveSubscription(ctx context.Context, id string) error {
	return c.change(ctx, func(ctx context.Context) error {
		next := c.current()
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
	next.Collapsed = slices.DeleteFunc(next.Collapsed, func(s string) bool { return s == sub.ID })
	return c.updateSubscription(ctx, next, store.Subscription{ID: sub.ID}, stale...)
}

func (c *Core) RemoveNode(ctx context.Context, ref domain.NodeRef) error {
	if ref.NodeID == "" {
		return errors.New("missing node ID")
	}
	return c.change(ctx, func(ctx context.Context) error {
		next := c.current()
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
			return c.updateSubscription(ctx, next, sub, ref)
		}
		return fmt.Errorf("node not found: %s", ref.NodeID)
	})
}

func (c *Core) updateSubscription(ctx context.Context, state store.State, sub store.Subscription, stale ...domain.NodeRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	index := func(ref domain.NodeRef) int {
		return slices.IndexFunc(sub.Nodes, func(n domain.Node) bool { return n.ID == ref.NodeID })
	}
	for _, ref := range []*domain.NodeRef{&state.Active, &state.Last} {
		if ref.SubscriptionID == sub.ID && index(*ref) < 0 {
			*ref = domain.NodeRef{}
		}
	}
	if p := state.Pending; p != nil && p.Ref.SubscriptionID == sub.ID && index(p.Ref) < 0 {
		state.Pending = nil
	}

	status := c.conn.Status()
	if !status.Connected || status.NodeRef.SubscriptionID != sub.ID {
		return c.commit(state, stale...)
	}
	i := index(status.NodeRef)
	if i < 0 {
		return c.finishDisconnect(ctx, state, stale...)
	}
	next := sub.Nodes[i]
	if !slices.Contains(stale, status.NodeRef) {
		err := c.commit(state, stale...)
		if err == nil && next.Name != status.NodeName {
			c.conn.Rename(status.NodeRef, next.Name)
		}
		return err
	}
	prev, _, err := find(c.changing.prevState.Subscriptions, status.NodeRef)
	if err != nil {
		return err
	}
	if err := c.drainProbes(ctx); err != nil {
		return err
	}
	err = cmp.Or(c.apply(ctx, next, status, state.Settings), ctx.Err())
	if err == nil {
		err = c.commit(state, stale...)
	}
	if err != nil {
		return c.restoreError(err, c.apply(context.WithoutCancel(ctx), prev, status, state.Settings))
	}
	return nil
}

func (c *Core) MoveSubscription(ctx context.Context, id string, dir int) error {
	if err := c.lockChange(ctx, true); err != nil {
		return err
	}
	defer c.opMu.Unlock()
	next := c.current()
	i, err := subIndex(next.Subscriptions, id)
	if err != nil {
		return err
	}
	if !domain.Reorder(next.Subscriptions, i, dir) {
		return nil
	}
	return c.commit(next)
}
