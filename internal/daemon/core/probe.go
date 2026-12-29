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

type probeBatch struct {
	ctx     context.Context
	cancel  context.CancelFunc
	pending []*probeNode
	waiters int
}

type probeNode struct {
	ref     domain.NodeRef
	batch   *probeBatch
	index   int
	done    chan struct{}
	waiters int
	err     error
}

func (n *probeNode) release(count int) {
	n.waiters -= count
	n.batch.waiters -= count
	if n.batch.waiters == 0 {
		n.batch.cancel()
	}
}

func (c *Core) finishProbe(node *probeNode) {
	delete(c.probing, node.ref)
	node.batch.pending[node.index] = nil
	node.release(node.waiters)
}

func (c *Core) forgetProbeLocked(ref domain.NodeRef) {
	delete(c.probes, ref)
	if node := c.probing[ref]; node != nil {
		c.finishProbe(node)
		node.err = context.Canceled
		close(node.done)
	}
}

// the engine lock waits for probes to finish
func (c *Core) cancelProbes() {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	for _, node := range c.probing {
		node.batch.cancel()
	}
}

func (c *Core) Probe(ctx context.Context, subID, nodeID string) error {
	ctx, cancel := c.operationContext(ctx)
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
	if err := c.waitWriterLocked(ctx); err != nil {
		return nil, err
	}
	refs, nodes, err := probeTargets(c.state.Subscriptions, subID, nodeID)
	if err != nil {
		return nil, err
	}

	var batch *probeBatch
	runNodes := nodes[:0]
	wait := make([]*probeNode, len(refs))
	for i, ref := range refs {
		node := c.probing[ref]
		if node == nil || node.batch.ctx.Err() != nil {
			if batch == nil {
				jobCtx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
				batch = &probeBatch{ctx: jobCtx, cancel: cancel, pending: make([]*probeNode, 0, len(refs)-i)}
			}
			node = &probeNode{ref: ref, batch: batch, index: len(batch.pending), done: make(chan struct{})}
			c.probing[ref] = node
			batch.pending = append(batch.pending, node)
			runNodes = append(runNodes, nodes[i])
		}
		node.waiters++
		node.batch.waiters++
		wait[i] = node
	}
	if batch != nil {
		c.publishLocked()
		settings := c.state.Settings
		c.work.Go(func() { c.runProbe(batch, runNodes, settings) })
	}
	return wait, nil
}

func (c *Core) runProbe(batch *probeBatch, nodes []domain.Node, settings domain.Settings) {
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
	err := c.conn.Probe(batch.ctx, nodes, settings, func(index int, result engine.Result) {
		c.stMu.Lock()
		defer c.stMu.Unlock()
		node := batch.pending[index]
		if batch.ctx.Err() != nil || node == nil {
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
	batch.cancel()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("cannot probe: ", err)
	}
	c.stMu.Lock()
	defer c.stMu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	for _, node := range batch.pending {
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
}

func probeTargets(subscriptions []store.Subscription, subID, nodeID string) ([]domain.NodeRef, []domain.Node, error) {
	const limit = 512
	count := 0
	var refs []domain.NodeRef
	var nodes []domain.Node
	for _, sub := range subscriptions {
		if subID != "" && sub.ID != subID {
			continue
		}
		for i := range sub.Nodes {
			node := &sub.Nodes[i]
			if nodeID != "" && node.ID != nodeID {
				continue
			}
			count++
			if count <= limit {
				refs = append(refs, domain.NodeRef{SubscriptionID: sub.ID, NodeID: node.ID})
				nodes = append(nodes, *node)
			}
		}
	}
	if count == 0 {
		return nil, nil, errors.New("nothing to probe")
	}
	if count > limit {
		return nil, nil, fmt.Errorf("too many nodes to probe: %d (maximum %d)", count, limit)
	}
	return refs, nodes, nil
}
