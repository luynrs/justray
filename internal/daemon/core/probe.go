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
}

type probeNode struct {
	ref     domain.NodeRef
	call    *probeCall
	done    chan struct{}
	waiters int
	err     error
}

func (call *probeCall) waiting() bool {
	for _, node := range call.pending {
		if node != nil && node.waiters > 0 {
			return true
		}
	}
	return false
}

func (c *Core) stopProbes() map[*probeCall]struct{} {
	if len(c.probing) == 0 {
		return nil
	}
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
	c.stMu.Lock()
	if err := cmp.Or(c.ctx.Err(), ctx.Err()); err != nil {
		c.stMu.Unlock()
		return err
	}
	if c.changing != nil {
		c.stMu.Unlock()
		return errChanging
	}
	refs, nodes, err := probeTargets(c.state.Subscriptions, subID, nodeID)
	if err != nil {
		c.stMu.Unlock()
		return err
	}

	var call *probeCall
	var runNodes []domain.Node
	wait := make([]*probeNode, 0, len(refs))
	for i, ref := range refs {
		if existing := c.probing[ref]; existing != nil && existing.call.ctx.Err() == nil {
			existing.waiters++
			wait = append(wait, existing)
			continue
		}
		if call == nil {
			jobCtx, jobCancel := context.WithTimeout(c.ctx, ipc.Timeout)
			call = &probeCall{
				ctx: jobCtx, cancel: jobCancel, done: make(chan struct{}),
				pending: make([]*probeNode, 0, len(refs)-i),
			}
		}
		node := &probeNode{ref: ref, call: call, done: make(chan struct{}), waiters: 1}
		c.probing[ref] = node
		call.pending = append(call.pending, node)
		runNodes = append(runNodes, nodes[i])
		wait = append(wait, node)
	}
	if call != nil {
		c.publishLocked()
		go c.runProbe(call, runNodes, c.state.Settings.Clone())
	}
	c.stMu.Unlock()

	defer func() {
		c.stMu.Lock()
		defer c.stMu.Unlock()
		cancelled := false
		for _, node := range wait {
			node.waiters--
			owner := node.call
			if node.waiters == 0 && owner.ctx.Err() == nil && !owner.waiting() {
				owner.cancel()
				cancelled = true
			}
		}
		if cancelled {
			c.publishLocked()
		}
	}()
	for _, node := range wait {
		select {
		case <-node.done:
			err = cmp.Or(err, node.err)
		case <-ctx.Done():
			return cmp.Or(err, ctx.Err())
		}
	}
	return cmp.Or(err, ctx.Err())
}

func (c *Core) runProbe(call *probeCall, nodes []domain.Node, settings domain.Settings) {
	done := make(chan error, 1)
	var ready []*probeNode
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
	go func() {
		done <- c.conn.Probe(call.ctx, nodes, settings, func(index int, result engine.Result) {
			c.stMu.Lock()
			node := call.pending[index]
			if call.ctx.Err() != nil || node == nil {
				c.stMu.Unlock()
				return
			}
			call.pending[index] = nil
			accepted := c.probing[node.ref] == node
			if accepted {
				c.probes[node.ref] = result
				delete(c.probing, node.ref)
			}
			ready = append(ready, node)
			if !call.waiting() {
				call.cancel()
			}
			c.stMu.Unlock()
			if accepted && result.Failure == "failed" && result.Error != "" {
				log.Warn(fmt.Sprintf("probe failed for %q: %q", nodes[index].Name, result.Error))
			}
		})
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.stMu.Lock()
			flush()
			c.stMu.Unlock()
		case err := <-done:
			call.cancel()
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Error("probe failed: ", err)
			}
			c.stMu.Lock()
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
			call.pending = nil
			flush()
			close(call.done)
			c.stMu.Unlock()
			return
		}
	}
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
