package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

type probeCall struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	pending []*probeNode
	waiters int
}

type probeNode struct {
	ref     domain.NodeRef
	call    *probeCall
	index   int
	done    chan struct{}
	waiters int
	err     error
}

func (n *probeNode) release(count int) {
	n.waiters -= count
	n.call.waiters -= count
	if n.call.waiters == 0 {
		n.call.cancel()
	}
}

func (c *Core) finishProbe(node *probeNode) {
	delete(c.probing, node.ref)
	node.call.pending[node.index] = nil
	node.release(node.waiters)
}

func (c *Core) cancelProbes() map[*probeCall]struct{} {
	probes := make(map[*probeCall]struct{})
	for _, node := range c.probing {
		probes[node.call] = struct{}{}
	}
	for call := range probes {
		call.cancel()
	}
	return probes
}

func (c *Core) Probe(ctx context.Context, subID, nodeID string) error {
	ctx, cancel := c.context(ctx)
	defer cancel()
	wait, err := c.startProbe(ctx, subID, nodeID)
	if err != nil {
		return err
	}
	for i, node := range wait {
		select {
		case <-node.done:
			err = cmp.Or(err, node.err)
		case <-ctx.Done():
			c.stMu.Lock()
			for _, pending := range wait[i:] {
				if c.probing[pending.ref] == pending {
					pending.release(1)
				}
			}
			c.publishLocked()
			c.stMu.Unlock()
			return cmp.Or(err, ctx.Err())
		}
	}
	return cmp.Or(err, ctx.Err())
}

func (c *Core) startProbe(ctx context.Context, subID, nodeID string) ([]*probeNode, error) {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	if err := cmp.Or(c.ctx.Err(), ctx.Err()); err != nil {
		return nil, err
	}
	if c.changing != nil {
		return nil, errChanging
	}
	refs, nodes, err := probeTargets(c.state.Subscriptions, subID, nodeID)
	if err != nil {
		return nil, err
	}

	var call *probeCall
	runNodes := nodes[:0]
	wait := make([]*probeNode, len(refs))
	for i, ref := range refs {
		node := c.probing[ref]
		if node == nil || node.call.ctx.Err() != nil {
			if call == nil {
				jobCtx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
				call = &probeCall{ctx: jobCtx, cancel: cancel, done: make(chan struct{}), pending: make([]*probeNode, 0, len(refs)-i)}
			}
			node = &probeNode{ref: ref, call: call, index: len(call.pending), done: make(chan struct{})}
			c.probing[ref] = node
			call.pending = append(call.pending, node)
			runNodes = append(runNodes, nodes[i])
		}
		node.waiters++
		node.call.waiters++
		wait[i] = node
	}
	if call != nil {
		c.publishLocked()
		go c.runProbe(call, runNodes, c.state.Settings.Clone())
	}
	return wait, nil
}

func (c *Core) runProbe(call *probeCall, nodes []domain.Node, settings domain.Settings) {
	var ready []*probeNode
	var timer *time.Timer
	flush := func() {
		if len(ready) == 0 {
			return
		}
		c.publishLocked()
		for _, node := range ready {
			close(node.done)
		}
		clear(ready)
		ready = ready[:0]
	}
	err := c.conn.Probe(call.ctx, nodes, settings, func(index int, result engine.Result) {
		c.stMu.Lock()
		defer c.stMu.Unlock()
		node := call.pending[index]
		if call.ctx.Err() != nil || node == nil {
			return
		}
		c.probes[node.ref] = result
		c.finishProbe(node)
		ready = append(ready, node)
		if len(ready) == 1 {
			timer = time.AfterFunc(100*time.Millisecond, func() {
				c.stMu.Lock()
				flush()
				c.stMu.Unlock()
			})
		}
	})
	call.cancel()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("cannot probe: ", err)
	}
	c.stMu.Lock()
	defer c.stMu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	for _, node := range call.pending {
		if node == nil {
			continue
		}
		if c.probing[node.ref] == node {
			delete(c.probing, node.ref)
		}
		node.err = err
		ready = append(ready, node)
	}
	flush()
	close(call.done)
}

func probeTargets(subs []store.Subscription, subID, nodeID string) ([]domain.NodeRef, []domain.Node, error) {
	var refs []domain.NodeRef
	var nodes []domain.Node
	for _, sub := range subs {
		if subID != "" && sub.ID != subID {
			continue
		}
		for _, node := range sub.Nodes {
			if nodeID != "" && node.ID != nodeID {
				continue
			}
			refs = append(refs, domain.NodeRef{SubscriptionID: sub.ID, NodeID: node.ID})
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 {
		return nil, nil, errors.New("nothing to probe")
	}
	if len(nodes) > 512 {
		return nil, nil, fmt.Errorf("too many nodes to probe: %d (maximum 512)", len(nodes))
	}
	return refs, nodes, nil
}
