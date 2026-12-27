package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/cryptotest"
	"testing/synctest"

	berrors "github.com/sagernet/bbolt/errors"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func verify(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func settingsHash(t *testing.T, s domain.Settings) string {
	t.Helper()
	hash, err := s.Hash()
	must(t, err)
	return hash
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
	return testCoreAt(t, t.TempDir(), instance, state)
}

func testCoreAt(t *testing.T, dir string, instance engine.Engine, state store.State) *Core {
	t.Helper()
	db, err := store.Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	must(t, db.SaveConfig(state.Settings))
	ids := make([]string, len(state.Subscriptions))
	for i, sub := range state.Subscriptions {
		ids[i] = sub.ID
	}
	must(t, db.SaveSubscriptions(state, ids...))
	conn := connection.New(t.Context(), dir, func(context.Context, string) engine.Engine { return instance })
	app, err := New(t.Context(), db, conn, subscription.New(t.Context()))
	must(t, err)
	t.Cleanup(app.Shutdown)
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
	status := app.Snapshot().Status
	verify(t, status.Connected && status.Port == 1080, "connected status: %+v", status)

	prev := app.Snapshot().Settings
	next := prev
	next.ProbeURL = "https://example.test/check"
	must(t, app.SetSettings(t.Context(), settingsHash(t, prev), next))
	verify(t, fake.applies == 1 && app.Snapshot().Settings.ProbeURL == next.ProbeURL, "changing the probe URL reapplied the connection or lost the setting")
	prev = next
	next.DNS = "1.1.1.1"
	must(t, app.SetSettings(t.Context(), settingsHash(t, prev), next))
	verify(t, fake.spec.Settings.DNS == next.DNS && app.Snapshot().Settings.DNS == next.DNS, "DNS setting did not reach engine and status: %q, %q", fake.spec.Settings.DNS, app.Snapshot().Settings.DNS)
	prev = app.Snapshot().Settings
	next.DNS = "dns-cloudflare/dns-query"
	err := app.SetSettings(t.Context(), settingsHash(t, prev), next)
	verify(t, err != nil, "accepted invalid DNS setting")
	verify(t, app.Snapshot().Settings.DNS == prev.DNS && fake.spec.Settings.DNS == prev.DNS, "invalid DNS changed active settings: %+v", app.Snapshot().Settings)
	must(t, app.SetTun(t.Context(), true))
	state, err := app.store.Load()
	must(t, err)
	verify(t, state.Mode == store.Tun && state.Connected && state.Selected.NodeID == "node" && state.Settings.DNS == prev.DNS && fake.spec.Tun, "saved state: %+v", state)
	changed, err := app.Disconnect(t.Context())
	must(t, err)
	state, err = app.store.Load()
	must(t, err)
	verify(t, changed && !state.Connected && state.Mode == store.Tun && state.Selected.NodeID == "node" && !app.Snapshot().Status.Connected, "disconnected state: %+v", state)
	changed, err = app.Disconnect(t.Context())
	must(t, err)
	verify(t, !changed, "repeated disconnect reported a change")
}

func TestSettingsRollback(t *testing.T) {
	fake := &fakeEngine{}
	dir := t.TempDir()
	app := testCoreAt(t, dir, fake, store.State{
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
	})
	must(t, app.Connect(t.Context(), "node", "sub", nil))
	prev := app.Snapshot().Settings
	next := prev
	next.Port++
	fake.apply = func(engine.Spec) error {
		if s := app.Snapshot(); !s.Status.Busy || s.Status.Port != prev.Port || !s.Settings.Equal(prev) {
			t.Errorf("uncommitted settings visible during apply: %+v", s)
		}
		return nil
	}
	path := filepath.Join(dir, "config.json")
	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0o700))
	err := app.SetSettings(t.Context(), settingsHash(t, prev), next)
	verify(t, err != nil, "expected config write failure")
	verify(t, fake.applies == 3 && fake.spec.Settings.Equal(prev), "engine settings after %d applies: %+v", fake.applies, fake.spec.Settings)
	s := app.Snapshot()
	verify(t, !s.Status.Busy && s.Settings.Equal(prev) && s.Status.Connected && s.Status.Port == prev.Port, "settings rollback: %+v", s)
}

func TestSettingsOverwriteManualEdits(t *testing.T) {
	dir := t.TempDir()
	app := testCoreAt(t, dir, &fakeEngine{}, store.State{})
	prev := app.Snapshot().Settings
	next := prev
	next.Emoji = "on"
	path := filepath.Join(dir, "config.json")
	must(t, os.WriteFile(path, []byte(`{"connection":{"port":4321}}`), 0o600))
	must(t, app.SetSettings(t.Context(), settingsHash(t, prev), next))
	got, err := app.store.Load()
	must(t, err)
	verify(t, got.Settings.Port == prev.Port && got.Settings.Emoji == next.Emoji, "manual edit was not overwritten: %+v", got.Settings)
}

func TestSnapshotIsolation(t *testing.T) {
	app := testCore(t, &fakeEngine{}, store.State{
		Settings:      domain.Settings{Routing: domain.Routing{Direct: []string{"example.org"}}},
		Subscriptions: []store.Subscription{{ID: "sub", Collapsed: true, Nodes: []domain.Node{{ID: "node"}}}},
	})
	check := func(snapshot ipc.Snapshot) {
		t.Helper()
		snapshot.Settings.Direct[0] = "changed"
		snapshot.Subscriptions[0].SubscriptionID = "changed"
		snapshot.Nodes[0].NodeID = "changed"
		snapshot.Subscriptions[0].Collapsed = false
		s := app.Snapshot()
		verify(t, s.Settings.Direct[0] == "example.org" && s.Subscriptions[0].SubscriptionID == "sub" && s.Nodes[0].NodeID == "node" && s.Subscriptions[0].Collapsed, "client mutated committed state: %+v", s)
	}
	initial, updates, cancel := app.Watch()
	defer cancel()
	check(initial)
	must(t, app.SetTun(t.Context(), true))
	check(<-updates)
	check(app.Snapshot())
}

func TestFailedCommitKeepsState(t *testing.T) {
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{
		Subscriptions: []store.Subscription{
			{ID: "a", Collapsed: true, Nodes: []domain.Node{{ID: "first"}, {ID: "second"}}},
			{ID: "b", Collapsed: true},
		},
	})
	ctx := t.Context()
	must(t, app.Connect(ctx, "first", "a", nil))
	before := app.Snapshot()
	must(t, app.store.Close())

	check := func(name string, change func() error) {
		t.Helper()
		err := change()
		verify(t, errors.Is(err, berrors.ErrDatabaseNotOpen), "%s: expected database error, got %v", name, err)
		got := app.Snapshot()
		verify(t, reflect.DeepEqual(got, before) && fake.spec.Node.ID == "first" && !fake.spec.Tun && !fake.stopped, "%s: failed write changed the running state: %+v", name, got)
	}
	check("move", func() error { return app.MoveSubscription(ctx, "a", 1) })
	check("expand", func() error { return app.SetCollapsed(ctx, "a", new(false)) })
	check("remove", func() error { return app.RemoveSubscription(ctx, "a") })
	check("removeNode", func() error { return app.RemoveNode(ctx, before.Selected) })
	check("disconnect", func() error { _, err := app.Disconnect(ctx); return err })
	check("switch", func() error { return app.Connect(ctx, "second", "a", nil) })
	check("mode", func() error { return app.SetTun(ctx, true) })
}

func TestFailedConnectKeepsSession(t *testing.T) {
	saved := store.Session{Selected: domain.NodeRef{SubscriptionID: "sub", NodeID: "node"}, Mode: store.Proxy}
	app := testCore(t, &fakeEngine{}, store.State{
		Session: saved,
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{
			{ID: "node"},
			{ID: "invalid", TLS: &domain.TLS{Insecure: true}},
		}}},
	})
	err := app.Connect(t.Context(), "invalid", "sub", nil)
	verify(t, err != nil, "invalid connection succeeded")
	state, err := app.store.Load()
	must(t, err)
	s := app.Snapshot()
	verify(t, state.Session == saved && s.Selected == saved.Selected && !s.Status.Connected, "failed connection changed selection: %+v, %+v", state.Session, s.Status)
}

func TestRestoreRemovedNode(t *testing.T) {
	ref := domain.NodeRef{SubscriptionID: "sub", NodeID: "node"}
	app := testCore(t, &fakeEngine{}, store.State{})
	must(t, app.Restore(ref, nil))
	s := app.Snapshot()
	verify(t, !s.Status.Connected && s.Selected.NodeID == "" && s.Status.Error != "", "restart with removed node: %+v", s)
	changed, err := app.Disconnect(t.Context())
	must(t, err)
	verify(t, !changed && app.Snapshot().Status.Error == "", "clearing a restore error: changed=%v", changed)
}

func TestRestoreMissingID(t *testing.T) {
	check := func(id string) {
		t.Helper()
		app := testCore(t, &fakeEngine{}, store.State{
			Session:       store.Session{Selected: domain.NodeRef{SubscriptionID: "sub", NodeID: id}, Connected: true},
			Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "old-other"}}}},
		})
		must(t, app.Restore(domain.NodeRef{}, nil))
		s := app.Snapshot()
		verify(t, !s.Status.Connected && s.Status.Error != "", "restored missing node %q: %+v", id, s.Status)
		must(t, app.RemoveSubscription(t.Context(), "sub"))
		s = app.Snapshot()
		verify(t, s.Status.Error == "" && s.Selected == (domain.NodeRef{}), "removed subscription still affects status: %+v", s)
	}
	check("")
	check("old")
}

func TestRestore(t *testing.T) {
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{
		Session: store.Session{Selected: domain.NodeRef{SubscriptionID: "sub", NodeID: "node"}, Connected: true},
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{
			{ID: "node"},
			{ID: "invalid", TLS: &domain.TLS{Insecure: true}},
		}}},
	})
	must(t, app.Restore(domain.NodeRef{SubscriptionID: "sub", NodeID: "invalid"}, nil))
	status := app.Snapshot().Status
	verify(t, status.Connected && !status.Tun && fake.spec.Node.ID == "node" && status.Error != "", "expected the saved connection and a TUN error, got %+v", status)
	app.Shutdown()
	state, err := app.store.Load()
	must(t, err)
	verify(t, !app.Snapshot().Status.Connected && fake.stopped && state.Connected && state.Selected.NodeID == "node", "shutdown lost saved connection: %+v", state)
}

func TestRestoreSameTun(t *testing.T) {
	ref := domain.NodeRef{SubscriptionID: "sub", NodeID: "node"}
	failure := errors.New("TUN unavailable")
	fake := &fakeEngine{apply: func(engine.Spec) error { return failure }}
	app := testCore(t, fake, store.State{
		Session:       store.Session{Selected: ref, Mode: store.Tun, Connected: true},
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
	})
	must(t, app.Restore(ref, nil))
	s := app.Snapshot().Status
	verify(t, fake.applies == 1 && !s.Connected && s.Error == failure.Error(), "TUN restore: %d attempts, status %+v", fake.applies, s)
}

func TestDisconnectError(t *testing.T) {
	app := testCore(t, &fakeEngine{closeErr: io.ErrUnexpectedEOF}, store.State{
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
	})
	must(t, app.Connect(t.Context(), "node", "sub", nil))
	_, err := app.Disconnect(t.Context())
	verify(t, err != nil, "expected disconnect error")
	state, err := app.store.Load()
	must(t, err)
	verify(t, !state.Connected && state.Selected.NodeID == "node", "saved selection after disconnect error: %+v", state)
}

func TestDisconnectDuringConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		fake := &fakeEngine{apply: func(engine.Spec) error {
			close(started)
			<-release
			return nil
		}}
		app := testCore(t, fake, store.State{
			Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "node"}}}},
		})
		up := make(chan error, 1)
		down := make(chan bool, 2)
		go func() { up <- app.Connect(t.Context(), "node", "sub", nil) }()
		<-started
		for range 2 {
			go func() {
				changed, err := app.Disconnect(t.Context())
				if err != nil {
					t.Error(err)
				}
				down <- changed
			}()
		}
		ctx, cancel := context.WithCancel(t.Context())
		mode := make(chan error, 1)
		go func() { mode <- app.SetTun(ctx, true) }()
		synctest.Wait()
		cancel()
		if err := <-mode; !errors.Is(err, context.Canceled) {
			t.Errorf("canceled mode change: %v", err)
		}
		close(release)
		must(t, <-up)
		first, second := <-down, <-down
		verify(t, first != second, "both disconnects reported changed=%t", first)
		state, err := app.store.Load()
		must(t, err)
		verify(t, !state.Connected && state.Mode == store.Proxy && state.Selected.NodeID == "node" && !app.Snapshot().Status.Connected, "lost disconnect: %+v", state.Session)
	})
}

func TestSubscriptions(t *testing.T) {
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{Subscriptions: []store.Subscription{
		{ID: "first", Nodes: []domain.Node{{ID: "node"}}},
		{ID: "second"},
	}})
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	must(t, app.Restore(domain.NodeRef{}, nil))
	must(t, app.SetTun(t.Context(), false))
	_, err := app.Disconnect(t.Context())
	must(t, err)
	must(t, app.SetCollapsed(t.Context(), "first", new(false)))
	must(t, app.MoveSubscription(t.Context(), "first", -1))
	select {
	case <-updates:
		t.Fatal("unchanged state notified watchers")
	default:
	}
	must(t, app.Connect(t.Context(), "node", "first", nil))
	must(t, app.MoveSubscription(t.Context(), "first", 1))
	snapshot := <-updates
	verify(t, len(snapshot.Subscriptions) == 2 && snapshot.Subscriptions[0].SubscriptionID == "second", "subscription order: %+v", snapshot.Subscriptions)
	must(t, app.RemoveSubscription(t.Context(), "first"))
	snapshot = <-updates
	verify(t, !snapshot.Status.Connected && snapshot.Selected.NodeID == "" && fake.stopped, "removed active subscription remained connected: %+v", snapshot)
	added, err := app.AddSubscription(t.Context(), "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls#new")
	must(t, err)
	state, err := app.store.Load()
	must(t, err)
	verify(t, len(state.Subscriptions) == 2 && state.Subscriptions[0].ID == "second" &&
		state.Subscriptions[1].ID == added.SubscriptionID && len(state.Subscriptions[1].Nodes) == 1 &&
		state.Selected.NodeID == "" && !state.Connected, "saved subscriptions: %+v", state)
}

func TestSubscriptionIDCollision(t *testing.T) {
	app := testCore(t, &fakeEngine{}, store.State{})
	url := socksSubscription(t, "", "socks://example.org:1080#node").URL
	add := func() {
		t.Helper()
		cryptotest.SetGlobalRandom(t, 1)
		_, err := app.AddSubscription(t.Context(), url)
		must(t, err)
	}
	add()
	add()
	state, err := app.store.Load()
	must(t, err)
	verify(t, len(state.Subscriptions) == 2 && state.Subscriptions[0].ID != state.Subscriptions[1].ID, "subscription collision: %+v", state.Subscriptions)
}

func TestConnectPrefix(t *testing.T) {
	app := testCore(t, &fakeEngine{}, store.State{Subscriptions: []store.Subscription{
		{ID: "a", Nodes: []domain.Node{{ID: "abcdef"}}},
		{ID: "b", Nodes: []domain.Node{{ID: "abc123"}, {ID: "abc"}}},
	}})
	reject := func(id string) {
		t.Helper()
		err := app.Connect(t.Context(), id, "", nil)
		verify(t, err != nil, "connected with missing or ambiguous ID %q", id)
	}
	reject("")
	reject("missing")
	reject("ab")
	must(t, app.Connect(t.Context(), "abc", "", nil))
	ref := app.Snapshot().Selected
	verify(t, ref.NodeID == "abc", "exact match lost to a prefix: %+v", ref)
	must(t, app.Connect(t.Context(), "abcd", "", nil))
	expected := domain.NodeRef{SubscriptionID: "a", NodeID: "abcdef"}
	saved, err := app.store.Load()
	must(t, err)
	verify(t, saved.Selected == expected && app.Snapshot().Status.NodeRef == expected, "incomplete node reference: %+v", saved.Selected)
	must(t, app.RemoveNode(t.Context(), expected))
	s := app.Snapshot()
	verify(t, !s.Status.Connected && s.Selected.NodeID == "", "removed node still selected: %+v", s)
}

func TestContextCanceled(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	app := testCore(t, &fakeEngine{}, store.State{
		Settings:      settings,
		Subscriptions: []store.Subscription{{ID: "sub", Nodes: []domain.Node{{ID: "n1"}}}},
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, updates, stop := app.Watch()
	defer stop()
	check := func(err error) {
		t.Helper()
		verify(t, errors.Is(err, context.Canceled), "want context.Canceled, got %v", err)
	}
	check(app.Connect(ctx, "n1", "sub", nil))
	_, err := app.Disconnect(ctx)
	check(err)
	check(app.SetTun(ctx, true))
	check(app.SetSettings(ctx, settingsHash(t, app.Snapshot().Settings), settings))
	_, err = app.AddSubscription(ctx, "https://example.com/sub")
	check(err)
	check(app.Probe(ctx, "sub", ""))
	select {
	case <-updates:
		t.Fatal("canceled command notified watchers")
	default:
	}
}
