package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

type probeCall struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	nodes   map[domain.NodeRef]*probeNode
	waiters int
}

type probeNode struct {
	call *probeCall
	done chan struct{}
	err  error
}

func (c *Core) Probe(ctx context.Context, sub, id string) error {
	ctx, cancel := c.context(ctx)
	defer cancel()
	c.stMu.Lock()
	if err := ctx.Err(); err != nil {
		c.stMu.Unlock()
		return err
	}
	if c.changing != nil {
		c.stMu.Unlock()
		return errChanging
	}
	refs, nodes, err := probeTargets(c.state.Subscriptions, sub, id)
	if err != nil {
		c.stMu.Unlock()
		return err
	}

	var call *probeCall
	var runRefs []domain.NodeRef
	var runNodes []domain.Node
	wait := make([]*probeNode, 0, len(refs))
	for i, ref := range refs {
		if existing := c.probing[ref]; existing != nil && existing.ctx.Err() == nil {
			existing.waiters++
			wait = append(wait, existing.nodes[ref])
			continue
		}
		if call == nil {
			jobCtx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
			call = &probeCall{
				ctx: jobCtx, cancel: cancel, done: make(chan struct{}),
				nodes: make(map[domain.NodeRef]*probeNode, len(refs)-i),
			}
		}
		node := &probeNode{call: call, done: make(chan struct{})}
		c.probing[ref] = call
		call.nodes[ref] = node
		call.waiters++
		wait = append(wait, node)
		runRefs = append(runRefs, ref)
		runNodes = append(runNodes, nodes[i])
	}
	if call != nil {
		c.publishLocked()
		go c.runProbe(call, runRefs, runNodes, c.state.Settings.Clone())
	}
	c.stMu.Unlock()

	defer func() {
		c.stMu.Lock()
		defer c.stMu.Unlock()
		changed := false
		for _, node := range wait {
			node.call.waiters--
			if node.call.waiters == 0 && node.call.ctx.Err() == nil {
				node.call.cancel()
				changed = true
			}
		}
		if changed {
			c.publishLocked()
		}
	}()
	for _, node := range wait {
		select {
		case <-node.done:
			err = cmp.Or(err, node.err)
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
	return errors.Join(err, ctx.Err())
}

func (c *Core) runProbe(call *probeCall, refs []domain.NodeRef, nodes []domain.Node, settings domain.Settings) {
	done := make(chan error, 1)
	var ready []*probeNode
	publish := func() {
		if len(ready) == 0 {
			return
		}
		c.publishLocked()
		for _, node := range ready {
			close(node.done)
		}
		ready = ready[:0]
	}
	go func() {
		done <- c.conn.Probe(call.ctx, nodes, settings, func(index int, result engine.Result) {
			c.stMu.Lock()
			defer c.stMu.Unlock()
			ref := refs[index]
			node := call.nodes[ref]
			if call.ctx.Err() != nil || node == nil {
				return
			}
			delete(call.nodes, ref)
			if c.probing[ref] == call {
				c.probes[ref] = result
				delete(c.probing, ref)
			}
			ready = append(ready, node)
		})
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// inter. res
			c.stMu.Lock()
			publish()
			c.stMu.Unlock()
		case err := <-done:
			call.cancel()
			c.stMu.Lock()
			for _, ref := range refs {
				if c.probing[ref] == call {
					delete(c.probing, ref)
				}
			}
			for _, node := range call.nodes {
				node.err = err
				ready = append(ready, node)
			}
			clear(call.nodes)
			c.publishLocked()
			for _, node := range ready {
				close(node.done)
			}
			close(call.done)
			c.stMu.Unlock()
			return
		}
	}
}

func probeTargets(subscriptions []store.Subscription, subID, nodeID string) ([]domain.NodeRef, []domain.Node, error) {
	var refs []domain.NodeRef
	var nodes []domain.Node
	for _, sub := range subscriptions {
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
