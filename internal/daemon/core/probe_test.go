package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

func probeCore(t *testing.T, n int, probe func(context.Context, domain.Node, domain.Settings) (engine.Result, error)) *Core {
	t.Helper()
	nodes := make([]domain.Node, n)
	for i := range nodes {
		nodes[i] = domain.Node{ID: fmt.Sprint(i), Name: "example node", Server: fmt.Sprintf("node-%d.example", i), Port: 443}
	}
	return testCore(t, &fakeEngine{probe: func(ctx context.Context, nodes []domain.Node, settings domain.Settings, onResult func(int, engine.Result)) error {
		errs := make([]error, len(nodes))
		var workers sync.WaitGroup
		for i, node := range nodes {
			workers.Go(func() {
				result, err := probe(ctx, node, settings)
				errs[i] = err
				if err == nil {
					onResult(i, result)
				}
			})
		}
		workers.Wait()
		return errors.Join(errs...)
	}}, store.State{Subscriptions: []store.Subscription{{ID: "s", Nodes: nodes}}})
}

func instantProbe(_ context.Context, _ domain.Node, _ domain.Settings) (engine.Result, error) {
	return engine.Result{Alive: true, Duration: 10}, nil
}

func TestProbeBatch(t *testing.T) {
	const n = 512
	var app *Core
	var updates int
	var observed sync.Mutex
	var prev *ipc.Snapshot
	probe := func(_ context.Context, _ domain.Node, _ domain.Settings) (engine.Result, error) {
		observed.Lock()
		defer observed.Unlock()
		if next := app.snapshot.Load(); prev != next {
			updates++
			prev = next
		}
		return engine.Result{Alive: true, Duration: 10}, nil
	}
	app = probeCore(t, n, probe)
	must(t, app.Probe(t.Context(), "s", ""))
	snapshot := app.Snapshot()
	if updates >= n/4 {
		t.Fatalf("probe published %d intermediate snapshots for a burst of %d results", updates, n)
	}
	for _, node := range snapshot.Nodes {
		if node.Probing || !node.Probed || !node.Alive || node.Duration != 10 {
			t.Fatalf("incomplete final result: %+v", node)
		}
	}
}

func TestProbeCanceled(t *testing.T) {
	app := probeCore(t, 2, instantProbe)
	prev := app.snapshot.Load()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := app.Probe(ctx, "s", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe: %v", err)
	}
	if next := app.snapshot.Load(); prev != next {
		t.Fatal("canceled probe changed published state")
	}
}

func TestSettingsDuringProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}, 1), make(chan struct{}, 1)
	app := probeCore(t, 1, func(ctx context.Context, _ domain.Node, _ domain.Settings) (engine.Result, error) {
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
	next := prev
	next.Port = -1
	if err := app.SetSettings(ctx, prev, next); err == nil {
		t.Fatal("invalid port accepted")
	}
	must(t, app.SetSettings(ctx, prev, prev))
	must(t, app.SetTun(ctx, false))
	if !app.Snapshot().Nodes[0].Probing {
		t.Fatal("selecting the current mode interrupted the probe")
	}
	next = prev
	next.RefreshEvery++
	next.Emoji, next.ForceTTY, next.Details.Transport = "on", "on", "on"
	must(t, app.SetSettings(ctx, prev, next))
	stale := prev
	prev = next
	next.Emoji, next.Port = stale.Emoji, prev.Port+1
	if err := app.SetSettings(ctx, stale, next); err == nil {
		t.Fatal("stale settings accepted")
	}
	if s := app.Snapshot(); !s.Settings.Equal(prev) || !s.Nodes[0].Probing || !s.Status.Connected {
		t.Fatalf("settings interrupted probe or connection: %+v", s)
	}
	saved, err := app.store.Load()
	must(t, err)
	if saved.Settings.Emoji != prev.Emoji || saved.Settings.ForceTTY != prev.ForceTTY || saved.Settings.Details != prev.Details {
		t.Fatalf("display settings not saved: %+v", saved.Settings)
	}
	release <- struct{}{}
	must(t, <-done)
	if node := app.Snapshot().Nodes[0]; node.Probing || !node.Alive || node.Duration != 10 {
		t.Fatalf("lost probe result: %+v", node)
	}

	done = probe()
	must(t, app.SetSettings(ctx, prev, next))
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected port change to cancel the probe, got %v", err)
	}
	if s := app.Snapshot(); !s.Settings.Equal(next) || s.Nodes[0].Probing || !s.Status.Connected || s.Status.Port != next.Port {
		t.Fatalf("network settings not applied: %+v", s)
	}
}

func TestProbeProgress(t *testing.T) {
	probe := func(ctx context.Context, node domain.Node, _ domain.Settings) (engine.Result, error) {
		if node.ID == "0" {
			return engine.Result{Alive: true, Duration: 10}, nil
		}
		<-ctx.Done()
		return engine.Result{}, ctx.Err()
	}
	app := probeCore(t, 2, probe)
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.Probe(ctx, "s", "") }()
	deadline := time.After(time.Second)
	for {
		select {
		case update := <-updates:
			if update.Nodes[0].Probed && update.Nodes[1].Probing {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled probe: %v", err)
				}
				final := app.Snapshot()
				if !final.Nodes[0].Probed || final.Nodes[0].Probing || final.Nodes[1].Probing {
					t.Fatalf("cancellation left incomplete results: %+v", final.Nodes)
				}
				return
			}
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
	release := map[string]chan struct{}{"0": make(chan struct{}), "1": make(chan struct{})}
	app := probeCore(t, 2, func(ctx context.Context, node domain.Node, _ domain.Settings) (engine.Result, error) {
		started <- node.ID
		select {
		case <-release[node.ID]:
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
			if id != want {
				t.Fatalf("started node %s, want %s", id, want)
			}
		case <-ctx.Done():
			t.Fatalf("node %s did not start: %v", want, ctx.Err())
		}
	}

	first, batch := make(chan error, 1), make(chan error, 1)
	go func() { first <- app.Probe(ctx, "s", "0") }()
	waitStarted("0")
	go func() { batch <- app.Probe(ctx, "s", "") }()
	waitStarted("1")
	close(release["1"])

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
	if s := app.Snapshot(); len(s.Nodes) != 3 || !s.Nodes[0].Probing || !s.Nodes[1].Probed {
		t.Fatalf("adding a node interrupted the probe: %+v", s.Nodes)
	}
	must(t, app.RemoveSubscription(ctx, extra.SubscriptionID))
	if err := app.Connect(ctx, "missing", "s", nil); err == nil {
		t.Fatal("connected to a missing node")
	}
	if s := app.Snapshot(); len(s.Nodes) != 2 || !s.Nodes[0].Probing || !s.Nodes[1].Probed {
		t.Fatalf("unrelated changes interrupted the probe: %+v", s.Nodes)
	}
	close(release["0"])
	for _, done := range []chan error{first, batch} {
		select {
		case err := <-done:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if got := app.Snapshot().Nodes; !got[0].Alive || !got[1].Alive || len(started) != 0 {
		t.Fatalf("incomplete or repeated probe: %+v", got)
	}
}
