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
			i := slices.IndexFunc(next.Subscriptions, func(sub store.Subscription) bool { return sub.ID == "default" })
			if i < 0 {
				next.Subscriptions = slices.Insert(next.Subscriptions, 0, store.Subscription{ID: "default", Name: "Default"})
				i = 0
			}
			next.Subscriptions[i].Nodes = append(slices.Clone(next.Subscriptions[i].Nodes), sub.Nodes...)
			sub = next.Subscriptions[i]
		} else {
			next.Subscriptions = slices.Insert(next.Subscriptions, 0, sub)
		}
		return c.commit(next)
	})
	if err != nil {
		return ipc.Subscription{}, err
	}
	return subView(sub, false), nil
}

func assign(nodes, previous []domain.Node) {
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
	for i, config := range configs {
		if matches := unmatched[config]; config != "" && len(matches) > 0 {
			nodes[matches[0]].ID = previous[i].ID
			unmatched[config] = matches[1:]
		}
	}
	for _, indices := range unmatched {
		for _, i := range indices {
			nodes[i].ID = store.NewNodeID()
		}
	}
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
		next.Collapsed = slices.DeleteFunc(next.Collapsed, func(s string) bool {
			return s == id
		})
		return c.finishDisconnect(ctx, next, dropConn)
	})
}

func (c *Core) RemoveNode(ctx context.Context, ref domain.NodeRef) error {
	return c.change(ctx, false, func(ctx context.Context) error {
		next := c.current()
		i := slices.IndexFunc(next.Subscriptions, func(sub store.Subscription) bool {
			return (ref.SubscriptionID == "" || sub.ID == ref.SubscriptionID) && sub.URL == "" &&
				slices.ContainsFunc(sub.Nodes, func(node domain.Node) bool { return node.ID == ref.NodeID })
		})
		if i < 0 {
			return fmt.Errorf("node not found: %s", ref.NodeID)
		}
		next.Subscriptions[i].Nodes = slices.DeleteFunc(slices.Clone(next.Subscriptions[i].Nodes), func(node domain.Node) bool { return node.ID == ref.NodeID })
		dropConn := c.sanitizeRefs(&next, next.Subscriptions[i])
		return c.finishDisconnect(ctx, next, dropConn)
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
	i := slices.IndexFunc(next.Subscriptions, func(sub store.Subscription) bool { return sub.ID == id })
	if i < 0 {
		return fmt.Errorf("subscription not found: %s", id)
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
