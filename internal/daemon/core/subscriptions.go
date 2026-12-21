package core

import (
	"cmp"
	"context"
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
	err = c.change(ctx, true, func(context.Context) error {
		next := c.current()
		for i := range sub.Nodes {
			sub.Nodes[i].ID = store.NewNodeID()
		}
		if parser.IsLink(sub.URL) {
			i, err := subIndex(next.Subscriptions, "default")
			if err != nil {
				i = len(next.Subscriptions)
				next.Subscriptions = append(next.Subscriptions, store.Subscription{ID: "default", Name: "Default"})
			}
			next.Subscriptions[i].Nodes = append(slices.Clone(next.Subscriptions[i].Nodes), sub.Nodes...)
			sub = next.Subscriptions[i]
		} else {
			next.Subscriptions = append(next.Subscriptions, sub)
		}
		return c.commit(next)
	})
	if err != nil {
		return ipc.Subscription{}, err
	}
	return subView(sub, false), nil
}

func assign(nodes, previous []domain.Node) []string {
	type nodeMatch struct{ config, name string }
	byName := make(map[nodeMatch][]int, len(previous))
	configs := make([]string, len(previous))
	for i, node := range previous {
		configs[i] = outbound.ConfigKey(node)
		key := nodeMatch{configs[i], node.Name}
		byName[key] = append(byName[key], i)
	}

	unmatched := make(map[string][]int)
	for i := range nodes {
		key := nodeMatch{outbound.ConfigKey(nodes[i]), nodes[i].Name}
		if matches := byName[key]; len(matches) > 0 {
			nodes[i].ID = previous[matches[0]].ID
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
	old := make(map[profile][]string)
	for i, config := range configs {
		if config == "" {
			continue
		}
		if matches := unmatched[config]; len(matches) > 0 {
			nodes[matches[0]].ID = previous[i].ID
			unmatched[config] = matches[1:]
		} else {
			k := profileKey(previous[i])
			old[k] = append(old[k], previous[i].ID)
		}
	}

	fresh := make(map[profile][]int)
	for _, indices := range unmatched {
		for _, i := range indices {
			k := profileKey(nodes[i])
			fresh[k] = append(fresh[k], i)
		}
	}
	var changed []string
	for k, indices := range fresh {
		if ids := old[k]; len(ids) == 1 && len(indices) == 1 {
			nodes[indices[0]].ID = ids[0]
			changed = append(changed, ids[0])
			continue
		}
		for _, i := range indices {
			nodes[i].ID = store.NewNodeID()
		}
	}
	return changed
}

func (c *Core) RemoveSubscription(ctx context.Context, id string) error {
	return c.change(ctx, false, func(ctx context.Context) error {
		next := c.current()
		count := len(next.Subscriptions)
		next.Subscriptions = slices.DeleteFunc(next.Subscriptions, func(sub store.Subscription) bool {
			return sub.ID == id
		})
		if len(next.Subscriptions) == count {
			return fmt.Errorf("subscription not found: %s", id)
		}
		dropConn := c.sanitizeRefs(&next, store.Subscription{ID: id})
		next.Collapsed = slices.DeleteFunc(next.Collapsed, func(s string) bool { return s == id })
		return c.finishDisconnect(ctx, next, dropConn)
	})
}

func (c *Core) RemoveNode(ctx context.Context, ref domain.NodeRef) error {
	return c.change(ctx, false, func(ctx context.Context) error {
		next := c.current()
		match := func(n domain.Node) bool { return n.ID == ref.NodeID }
		for i, sub := range next.Subscriptions {
			if sub.URL != "" || ref.SubscriptionID != "" && sub.ID != ref.SubscriptionID || !slices.ContainsFunc(sub.Nodes, match) {
				continue
			}
			sub.Nodes = slices.DeleteFunc(slices.Clone(sub.Nodes), match)
			next.Subscriptions[i] = sub
			drop := c.sanitizeRefs(&next, sub)
			return c.finishDisconnect(ctx, next, drop)
		}
		return fmt.Errorf("node not found: %s", ref.NodeID)
	})
}

func (c *Core) MoveSubscription(ctx context.Context, id string, dir int) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := cmp.Or(c.ctx.Err(), ctx.Err()); err != nil {
		return err
	}
	if c.changing != nil {
		return errChanging
	}
	next := c.current()
	i, err := subIndex(next.Subscriptions, id)
	if err != nil {
		return err
	}
	if !domain.Reorder(next.Subscriptions, i, dir) {
		return nil
	}
	if err := c.commit(next); err != nil {
		return err
	}
	c.publish()
	return nil
}
