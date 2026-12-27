package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
)

func probeNodes(n int) []domain.Node {
	nodes := make([]domain.Node, n)
	for i := range nodes {
		nodes[i].ID = fmt.Sprint(i)
	}
	return nodes
}

func probeCore(t *testing.T, n int, probe func(context.Context, string) (engine.Result, error)) *Core {
	t.Helper()
	fake := &fakeEngine{probe: func(ctx context.Context, nodes []domain.Node, _ domain.Settings, onResult func(int, engine.Result)) error {
		for i, node := range nodes {
			result, err := probe(ctx, node.ID)
			if err != nil {
				return err
			}
			onResult(i, result)
		}
		return nil
	}}
	return testCore(t, fake, store.State{Subscriptions: []store.Subscription{{ID: "s", Nodes: probeNodes(n)}}})
}

func successfulProbe(_ context.Context, nodes []domain.Node, _ domain.Settings, onResult func(int, engine.Result)) error {
	for i := range nodes {
		onResult(i, engine.Result{Alive: true, Duration: 10})
	}
	return nil
}

func TestProbeResults(t *testing.T) {
	app := testCore(t, &fakeEngine{probe: successfulProbe}, store.State{Subscriptions: []store.Subscription{
		{ID: "default", Nodes: probeNodes(512)},
		{ID: "sub", Nodes: []domain.Node{{ID: "extra"}}},
	}})
	must(t, app.Probe(t.Context(), "default", ""))
	nodes := app.Snapshot().Nodes
	verify(t, len(nodes) == 513 && !nodes[512].Probed, "group probe changed unrelated nodes")
	for _, node := range nodes[:512] {
		verify(t, node.Probed && !node.Probing && node.Alive && node.Duration == 10, "probe result: %+v", node)
	}
	err := app.Probe(t.Context(), "", "")
	verify(t, err != nil, "accepted an oversized probe")
}

func TestSettingsDuringProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}, 1), make(chan struct{}, 1)
	app := probeCore(t, 1, func(ctx context.Context, _ string) (engine.Result, error) {
		started <- struct{}{}
		select {
		case <-release:
			return engine.Result{Alive: true, Duration: 10}, nil
		case <-ctx.Done():
			return engine.Result{}, ctx.Err()
		}
	})
	must(t, app.Connect(ctx, "0", "s", nil))
	probe := func() <-chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- app.Probe(ctx, "", "") }()
		select {
		case <-started:
		case err := <-done:
			t.Fatalf("probe ended before it started: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return done
	}
	done := probe()
	prev := app.Snapshot().Settings
	base := settingsHash(t, prev)
	next := prev
	next.Port = -1
	err := app.SetSettings(ctx, base, next)
	verify(t, err != nil, "accepted an invalid port")
	must(t, app.SetSettings(ctx, base, prev))
	must(t, app.SetTun(ctx, false))
	verify(t, app.Snapshot().Nodes[0].Probing, "selecting the current mode interrupted the probe")
	next = prev
	next.RefreshEvery++
	next.Emoji, next.ForceTTY, next.Details.Transport = "on", "on", "on"
	must(t, app.SetSettings(ctx, base, next))
	prev = next
	next.Emoji, next.Port = "off", prev.Port+1
	err = app.SetSettings(ctx, base, next)
	verify(t, err != nil, "stale settings accepted")
	s := app.Snapshot()
	verify(t, s.Settings.Equal(prev) && s.Nodes[0].Probing && s.Status.Connected, "settings interrupted probe or connection: %+v", s)
	saved, err := app.store.Load()
	must(t, err)
	verify(t, saved.Settings.Emoji == prev.Emoji && saved.Settings.ForceTTY == prev.ForceTTY && saved.Settings.Details == prev.Details, "display settings not saved: %+v", saved.Settings)
	release <- struct{}{}
	must(t, <-done)
	node := app.Snapshot().Nodes[0]
	verify(t, !node.Probing && node.Alive && node.Duration == 10, "lost probe result: %+v", node)
	done = probe()
	must(t, app.SetSettings(ctx, settingsHash(t, prev), next))
	err = <-done
	verify(t, errors.Is(err, context.Canceled), "expected port change to cancel the probe, got %v", err)
	s = app.Snapshot()
	verify(t, s.Settings.Equal(next) && !s.Nodes[0].Probing && s.Status.Connected && s.Status.Port == next.Port, "network settings not applied: %+v", s)
	done = probe()
	prev = next
	next.ProbeURL = "https://example.test/check"
	must(t, app.SetSettings(ctx, settingsHash(t, prev), next))
	err = <-done
	verify(t, errors.Is(err, context.Canceled), "probe continued with the old URL: %v", err)
}

func TestProbeProgress(t *testing.T) {
	app := probeCore(t, 2, func(ctx context.Context, id string) (engine.Result, error) {
		if id == "0" {
			return engine.Result{Alive: true, Duration: 10}, nil
		}
		<-ctx.Done()
		return engine.Result{}, ctx.Err()
	})
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.Probe(ctx, "s", "") }()
	deadline := time.After(time.Second)
	for {
		select {
		case update := <-updates:
			if !update.Nodes[0].Probed || !update.Nodes[1].Probing {
				continue
			}
			cancel()
			err := <-done
			verify(t, errors.Is(err, context.Canceled), "canceled probe: %v", err)
			final := app.Snapshot()
			verify(t, final.Nodes[0].Probed && !final.Nodes[0].Probing && !final.Nodes[1].Probing, "cancellation left incomplete results: %+v", final.Nodes)
			return
		case <-deadline:
			cancel()
			t.Fatal("results were withheld until the slow probe completed: ", <-done)
		}
	}
}

func TestProbeOverlap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan string, 3)
	release0, release1 := make(chan struct{}), make(chan struct{})
	app := probeCore(t, 2, func(ctx context.Context, id string) (engine.Result, error) {
		started <- id
		release := release0
		if id == "1" {
			release = release1
		}
		select {
		case <-release:
			return engine.Result{Alive: true, Duration: 10}, nil
		case <-ctx.Done():
			return engine.Result{}, ctx.Err()
		}
	})
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	waitStarted := func(want string) {
		t.Helper()
		select {
		case id := <-started:
			verify(t, id == want, "started node %s, want %s", id, want)
		case <-ctx.Done():
			t.Fatalf("node %s did not start: %v", want, ctx.Err())
		}
	}
	first, batch := make(chan error, 1), make(chan error, 1)
	go func() { first <- app.Probe(ctx, "s", "0") }()
	waitStarted("0")
	go func() { batch <- app.Probe(ctx, "s", "") }()
	waitStarted("1")
	close(release1)
	for complete := false; !complete; {
		select {
		case update := <-updates:
			complete = update.Nodes[0].Probing && update.Nodes[1].Probed
		case <-ctx.Done():
			t.Fatal("node 1 did not finish while node 0 was running")
		}
	}
	extra, err := app.AddSubscription(ctx, "socks://127.0.0.1:1080#extra")
	must(t, err)
	s := app.Snapshot()
	verify(t, len(s.Nodes) == 3 && s.Nodes[0].Probing && s.Nodes[1].Probed, "adding a node interrupted the probe: %+v", s.Nodes)
	must(t, app.RemoveSubscription(ctx, extra.SubscriptionID))
	err = app.Connect(ctx, "missing", "s", nil)
	verify(t, err != nil, "connected to a missing node")
	s = app.Snapshot()
	verify(t, len(s.Nodes) == 2 && s.Nodes[0].Probing && s.Nodes[1].Probed, "unrelated changes interrupted the probe: %+v", s.Nodes)
	close(release0)
	for _, done := range []chan error{first, batch} {
		select {
		case err := <-done:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	got := app.Snapshot().Nodes
	verify(t, got[0].Alive && got[1].Alive && len(started) == 0, "incomplete or repeated probe: %+v", got)
}
