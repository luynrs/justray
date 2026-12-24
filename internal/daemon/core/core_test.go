package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fakeEngine struct {
	closeErr error
	stopped  bool
	spec     engine.Spec
	applies  int
	apply    func(engine.Spec) error
	probe    func(context.Context, []domain.Node, domain.Settings, func(int, engine.Result)) error
}

func (f *fakeEngine) Apply(_ context.Context, spec engine.Spec) error {
	f.spec = spec
	f.applies++
	if f.apply != nil {
		return f.apply(spec)
	}
	return nil
}

func (f *fakeEngine) Stop() error {
	f.stopped = true
	return f.closeErr
}

func (f *fakeEngine) Running() bool { return !f.stopped }

func (f *fakeEngine) Probe(ctx context.Context, nodes []domain.Node, settings domain.Settings, onResult func(int, engine.Result)) error {
	if f.probe == nil {
		return errors.New("unexpected probe")
	}
	return f.probe(ctx, nodes, settings, onResult)
}

func testCore(t *testing.T, instance engine.Engine, state store.State) *Core {
	t.Helper()
	disk := store.Disk{Dir: t.TempDir()}
	must(t, disk.SaveState(state))
	must(t, disk.SaveConfig(state.Settings))
	app, err := New(t.Context(), disk, connection.New(t.Context(), "", func(context.Context, string) engine.Engine { return instance }), subscription.New(t.Context()))
	must(t, err)
	return app
}

func TestConnection(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.Port = 1080
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{
		Settings:      settings,
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
	})
	must(t, app.Connect(t.Context(), "node", "sub", nil))
	if status := app.Snapshot().Status; !status.Connected || status.Port != 1080 {
		t.Fatalf("connected status: %+v", status)
	}
	prev := app.Snapshot().Settings
	next := prev
	next.DNS = "1.1.1.1"
	must(t, app.SetSettings(t.Context(), prev, next))
	if fake.spec.Settings.DNS != next.DNS || app.Snapshot().Settings.DNS != next.DNS {
		t.Fatalf("DNS setting did not reach engine and status: %q, %q", fake.spec.Settings.DNS, app.Snapshot().Settings.DNS)
	}
	prev = app.Snapshot().Settings
	next.DNS = "dns-cloudflare/dns-query"
	if err := app.SetSettings(t.Context(), prev, next); err == nil || app.Snapshot().Settings.DNS != prev.DNS || fake.spec.Settings.DNS != prev.DNS {
		t.Fatalf("invalid DNS changed active settings: %v", err)
	}
	must(t, app.SetTun(t.Context(), true))
	state, err := app.store.Load()
	if err != nil || !state.Tun || state.Active.NodeID != "node" || state.Settings.DNS != prev.DNS || !fake.spec.Tun {
		t.Fatalf("saved state: %+v, %v", state, err)
	}
	must(t, app.Disconnect(t.Context()))
	state, err = app.store.Load()
	if err != nil || state.Active != (domain.NodeRef{}) || app.Snapshot().Status.Connected {
		t.Fatalf("disconnected state: %+v, %v", state, err)
	}
}

func TestSettingsRollback(t *testing.T) {
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
	})
	must(t, app.Connect(t.Context(), "node", "sub", nil))
	prev := app.Snapshot().Settings
	next := prev
	next.Port++
	app.store.Dir = filepath.Join(app.store.Dir, "missing")
	if err := app.SetSettings(t.Context(), prev, next); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected config write failure, got %v", err)
	}
	if fake.applies != 3 || !fake.spec.Settings.Equal(prev) {
		t.Fatalf("engine settings after %d applies: %+v", fake.applies, fake.spec.Settings)
	}
	if s := app.Snapshot(); !s.Settings.Equal(prev) || !s.Status.Connected || s.Status.Port != prev.Port {
		t.Fatalf("settings rollback: %+v", s)
	}
}

func TestRestore(t *testing.T) {
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{
		Active:  domain.NodeRef{SubscriptionID: "sub", NodeID: "node"},
		Pending: &store.Pending{Ref: domain.NodeRef{SubscriptionID: "sub", NodeID: "pending"}, Tun: true},
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{
			{ID: "node"}, {ID: "pending", TLS: &domain.TLS{Insecure: true}},
		}}},
	})
	app.stMu.Lock()
	app.state.Settings.Autostart = "on"
	app.stMu.Unlock()
	must(t, app.Restore())
	if status := app.Snapshot().Status; !status.Connected || status.Tun || fake.spec.Node.ID != "node" || status.Error == "" {
		t.Fatalf("expected the saved connection and a pending TUN error, got %+v", status)
	}
	app.Shutdown()
	state, err := app.store.Load()
	if err != nil || app.Snapshot().Status.Connected || !fake.stopped || state.Active.NodeID != "node" || state.Pending != nil {
		t.Fatalf("shutdown lost saved connection: %+v, %v", state, err)
	}
}

func TestDisconnectError(t *testing.T) {
	app := testCore(t, &fakeEngine{closeErr: io.ErrUnexpectedEOF}, store.State{
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
	})
	must(t, app.Connect(t.Context(), "node", "sub", nil))
	if err := app.Disconnect(t.Context()); err == nil {
		t.Fatal("expected disconnect error")
	}
	state, err := app.store.Load()
	if err != nil || state.Active != (domain.NodeRef{}) {
		t.Fatalf("active node remained after disconnect error: %+v, %v", state.Active, err)
	}
}

func TestProbeResults(t *testing.T) {
	probe := func(_ context.Context, nodes []domain.Node, _ domain.Settings, onResult func(int, engine.Result)) error {
		for i := range nodes {
			onResult(i, engine.Result{Alive: true, Duration: 10})
		}
		return nil
	}
	app := testCore(t, &fakeEngine{probe: probe}, store.State{Subscriptions: []store.Subscription{
		{ID: "default", Nodes: []domain.Node{{ID: "first"}}},
		{ID: "sub", URL: "https://example.com/sub", Nodes: []domain.Node{{ID: "second"}}},
	}})
	must(t, app.Probe(t.Context(), "default", ""))
	if nodes := app.Snapshot().Nodes; !nodes[0].Probed || nodes[1].Probed {
		t.Fatalf("default group probe: %+v", nodes)
	}
	must(t, app.Probe(t.Context(), "", ""))
	for _, node := range app.Snapshot().Nodes {
		if !node.Probed || !node.Alive || node.Duration != 10 {
			t.Fatalf("probe result: %+v", node)
		}
	}
}

func TestSubscriptions(t *testing.T) {
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{Subscriptions: []store.Subscription{
		{ID: "first", Nodes: []domain.Node{{ID: "node"}}},
		{ID: "second"},
	}})
	must(t, app.Connect(t.Context(), "node", "first", nil))
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	must(t, app.MoveSubscription(t.Context(), "first", 1))
	if snapshot := <-updates; len(snapshot.Subscriptions) != 2 || snapshot.Subscriptions[0].SubscriptionID != "second" {
		t.Fatalf("subscription order: %+v", snapshot.Subscriptions)
	}
	must(t, app.RemoveSubscription(t.Context(), "first"))
	if snapshot := <-updates; snapshot.Status.Connected || snapshot.Selected.NodeID != "" || !fake.stopped {
		t.Fatalf("removed active subscription remained connected: %+v", snapshot)
	}
	added, err := app.AddSubscription(t.Context(), "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls#new")
	must(t, err)
	state, err := app.store.Load()
	if err != nil || len(state.Subscriptions) != 2 || state.Subscriptions[0].ID != "second" ||
		state.Subscriptions[1].ID != added.SubscriptionID || len(state.Subscriptions[1].Nodes) != 1 || state.Active.NodeID != "" {
		t.Fatalf("saved subscriptions: %+v, %v", state, err)
	}
}

func TestFind(t *testing.T) {
	subs := []store.Subscription{
		{ID: "a", Nodes: []domain.Node{{ID: "0123456789abcdef"}}},
		{ID: "b", Nodes: []domain.Node{{ID: "0123fedcba987654"}}},
	}
	if _, _, err := find(subs, domain.NodeRef{NodeID: "ffff"}); err == nil {
		t.Fatalf("missing node: %v", err)
	}
	if _, _, err := find(subs, domain.NodeRef{NodeID: "0123"}); err == nil {
		t.Fatalf("ambiguous node: %v", err)
	}
	_, ref, err := find(subs, domain.NodeRef{NodeID: "01234567"})
	if err != nil || ref != (domain.NodeRef{SubscriptionID: "a", NodeID: "0123456789abcdef"}) {
		t.Fatalf("unique node: ref=%+v err=%v", ref, err)
	}
}

func TestContextCanceled(t *testing.T) {
	settings, _ := domain.Settings{}.Normalize()
	app := testCore(t, &fakeEngine{}, store.State{
		Settings:      settings,
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "n1"}}}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fn := range []func() error{
		func() error { return app.Connect(ctx, "n1", "sub", nil) },
		func() error { return app.Disconnect(ctx) },
		func() error { return app.SetTun(ctx, true) },
		func() error { return app.SetSettings(ctx, app.Snapshot().Settings, settings) },
		func() error { _, err := app.AddSubscription(ctx, "https://example.com/sub"); return err },
	} {
		if err := fn(); !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	}
}

func TestNewMalformed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	must(t, os.WriteFile(path, []byte("invalid: {json: broken"), 0o600))
	conn := connection.New(context.Background(), "", nil)
	subs := subscription.New(context.Background())
	if _, err := New(t.Context(), store.Disk{Dir: dir}, conn, subs); err == nil {
		t.Fatal("want error on malformed JSON configuration")
	}
}
