package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	berrors "github.com/sagernet/bbolt/errors"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

func TestRefreshReality(t *testing.T) {
	const link = "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=reality&pbk=pub&sid="
	var body atomic.Value
	set := func(nodes ...string) {
		body.Store(link + strings.Join(nodes, "\n"+link))
	}
	set("1234#node", "abcd#keep", "abcd#node", "1111#split", "2222#merge", "3333#merge", "1111#both", "2222#both")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer server.Close()
	fake := &fakeEngine{probe: successfulProbe}
	app := testCore(t, fake, store.State{})
	sub, err := app.AddSubscription(t.Context(), server.URL)
	must(t, err)
	prev := app.Snapshot()
	must(t, app.Connect(t.Context(), prev.Nodes[0].NodeID, sub.SubscriptionID, nil))
	must(t, app.Probe(t.Context(), sub.SubscriptionID, ""))
	prevIDs := make(map[string]bool, len(prev.Nodes))
	for _, node := range prev.Nodes {
		prevIDs[node.NodeID] = true
	}
	set("5678#node", "abcd#renamed", "abcd#keep", "4444#split", "5555#split", "6666#merge", "4444#both", "5555#both")
	must(t, app.RefreshSubscriptions(t.Context()))
	next := app.Snapshot()
	verify(t, next.Status.Connected && next.Status.NodeRef == prev.Nodes[0].Ref(), "refresh lost connection: %+v", next.Status)
	verify(t, fake.spec.Node.Reality != nil && fake.spec.Node.Reality.ShortID == "5678", "refresh kept stale Reality options: %+v", fake.spec.Node.Reality)
	verify(t, !next.Nodes[0].Probed && next.Nodes[1].Probed && next.Nodes[2].Probed, "only the changed config should lose its probe")
	verify(t, next.Nodes[1].Ref() == prev.Nodes[2].Ref() && next.Nodes[2].Ref() == prev.Nodes[1].Ref(), "rename took the ID of an exact match")
	for _, node := range next.Nodes[3:] {
		verify(t, node.NodeID != "" && !prevIDs[node.NodeID], "ambiguous profile inherited an ID: %q", node.NodeID)
	}
}

func socksSubscription(t *testing.T, id, link string) store.Subscription {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, link)
	}))
	t.Cleanup(server.Close)
	node := domain.Node{ID: "n", Name: "node", Protocol: domain.SOCKS, Server: "example.com", Port: 1080}
	return store.Subscription{ID: id, URL: server.URL, Nodes: []domain.Node{node}}
}

func TestRefreshRollback(t *testing.T) {
	sub := socksSubscription(t, "s", "socks://user:next@example.com:1080#node")
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{Subscriptions: []store.Subscription{sub}})
	must(t, app.Connect(t.Context(), "n", "s", new(true)))
	status := app.Snapshot().Status
	db := app.store
	applyErr := errors.New("rejected node")
	var restoreErr error
	fake.apply = func(spec engine.Spec) error {
		if spec.Node.Auth.Password == "next" {
			return applyErr
		}
		return restoreErr
	}
	check := func(want error) {
		t.Helper()
		err := app.RefreshSubscriptions(t.Context())
		verify(t, errors.Is(err, want), "refresh error: %v, want %v", err, want)
		saved, err := db.Load()
		must(t, err)
		s := app.Snapshot()
		verify(t, s.Status == status && s.Subscriptions[0].UpdatedAt.IsZero() &&
			saved.Subscriptions[0].Nodes[0].Auth == sub.Nodes[0].Auth && fake.spec.Node.Auth == sub.Nodes[0].Auth, "failed refresh changed the active node: %+v", s)
	}
	check(applyErr)
	applyErr = ipc.ErrElevate
	check(applyErr)
	applyErr = nil
	closed, err := store.Open(t.TempDir())
	must(t, err)
	must(t, closed.Close())
	app.store = closed
	check(berrors.ErrDatabaseNotOpen)
	restoreErr = errors.New("restore failed")
	err = app.RefreshSubscriptions(t.Context())
	verify(t, errors.Is(err, berrors.ErrDatabaseNotOpen) && errors.Is(err, restoreErr) && app.Snapshot().Status.Error == restoreErr.Error(), "lost write or rollback error: %v", err)
	verify(t, !app.Snapshot().Status.Connected && fake.stopped, "unsaved connection still active after rollback failed")
}

func TestRemoveDuringRefresh(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	app := testCore(t, &fakeEngine{}, store.State{
		Subscriptions: []store.Subscription{{ID: "feed", URL: server.URL}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.RefreshSubscriptions(ctx) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("refresh never started: %v", err)
	}
	must(t, app.RemoveSubscription(ctx, "feed"))
	err := <-done
	verify(t, errors.Is(err, context.Canceled), "refresh of removed subscription: %v", err)
}

func TestRefreshDuringProbe(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	fake := &fakeEngine{probe: func(ctx context.Context, nodes []domain.Node, _ domain.Settings, result func(int, engine.Result)) error {
		if len(nodes) == 1 {
			result(0, engine.Result{Alive: true, Duration: 12})
			return nil
		}
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			result(1, engine.Result{Alive: true})
			result(0, engine.Result{Alive: true})
			return nil
		}
	}}
	app := testCore(t, fake, store.State{Subscriptions: []store.Subscription{
		socksSubscription(t, "a", "socks://example.com:1080#renamed"),
		socksSubscription(t, "b", "socks://user:next@example.com:1080#node"),
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	must(t, app.Connect(ctx, "n", "a", nil))
	done := make(chan error, 1)
	go func() { done <- app.Probe(ctx, "", "") }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	must(t, app.RefreshSubscriptions(ctx))
	s := app.Snapshot()
	verify(t, s.Status.NodeName == "renamed" && fake.applies == 1 && s.Nodes[0].Probing && !s.Nodes[1].Probing && !s.Nodes[1].Probed, "refresh interrupted a rename or kept a stale probe: %+v", s)
	must(t, app.Probe(ctx, "b", "n"))
	close(release)
	err := <-done
	verify(t, errors.Is(err, context.Canceled), "changed node probe: %v", err)
	nodes := app.Snapshot().Nodes
	verify(t, nodes[0].Alive && nodes[1].Duration == 12, "lost an unrelated result or overwrote the new one: %+v", nodes)
}

func TestRefreshSelected(t *testing.T) {
	var fetched atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.UserAgent(), "JustRay/") {
			t.Error("cross-host redirect sent the original user agent")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/good", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls#node")
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/unselected":
			fetched.Store(true)
		default:
			http.Redirect(w, r, target.URL+"/redirect", http.StatusFound)
		}
	}))
	defer server.Close()
	app := testCore(t, &fakeEngine{}, store.State{Subscriptions: []store.Subscription{
		{ID: "good", URL: server.URL + "/good", Nodes: []domain.Node{{ID: "old"}}},
		{ID: "bad", Name: "original", URL: server.URL + "/bad"},
		{ID: "unselected", URL: server.URL + "/unselected"},
	}})
	must(t, app.Connect(t.Context(), "old", "good", nil))
	err := app.RefreshSubscriptions(t.Context(), "good", "bad", "missing")
	verify(t, err != nil, "expected a refresh error")
	state, err := app.store.Load()
	must(t, err)
	verify(t, len(state.Subscriptions[0].Nodes) == 1 && !state.Subscriptions[0].UpdatedAt.IsZero(), "successful refresh was not saved: %+v", state.Subscriptions[0])
	verify(t, state.Subscriptions[1].Name == "original" && state.Subscriptions[1].UpdatedAt.IsZero() && !fetched.Load(), "failed or unselected subscription changed: %+v", state.Subscriptions)
	verify(t, state.Selected == (domain.NodeRef{}) && !state.Connected && !app.Snapshot().Status.Connected, "removed node remained connected: %+v", state.Selected)
}

type refreshTransport func(*http.Request) (*http.Response, error)

func (f refreshTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestShutdownWaitsForRefresh(t *testing.T) {
	app := testCore(t, &fakeEngine{}, store.State{
		Subscriptions: []store.Subscription{{ID: "sub", URL: "https://example.org/feed"}},
	})
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		prev := http.DefaultTransport
		defer func() { http.DefaultTransport = prev }()
		http.DefaultTransport = refreshTransport(func(r *http.Request) (*http.Response, error) {
			close(started)
			<-r.Context().Done()
			<-release
			return nil, r.Context().Err()
		})
		refresh := make(chan error, 1)
		go func() { refresh <- app.RefreshSubscriptions(t.Context()) }()
		<-started
		done := make(chan struct{})
		go func() {
			app.Shutdown()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Error("shutdown did not wait for the refresh")
		default:
		}
		close(release)
		<-done
		err := <-refresh
		verify(t, errors.Is(err, context.Canceled), "refresh on shutdown: %v", err)
	})
}

func TestRefreshCanceled(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fast" {
			_, _ = io.WriteString(w, "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls#fast")
			return
		}
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	app := testCore(t, &fakeEngine{}, store.State{Subscriptions: []store.Subscription{
		{ID: "fast", URL: server.URL + "/fast"},
		{ID: "slow", URL: server.URL + "/slow"},
	}})
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.RefreshSubscriptions(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("refresh did not start")
	}
	for app.Snapshot().Subscriptions[0].UpdatedAt.IsZero() {
		select {
		case <-updates:
		case <-ctx.Done():
			t.Fatal("fast subscription did not finish")
		}
	}
	cancel()
	select {
	case err := <-done:
		verify(t, errors.Is(err, context.Canceled), "refresh error: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not stop")
	}
	finished := time.After(time.Second)
	for app.Snapshot().Subscriptions[1].Refreshing {
		select {
		case <-updates:
		case <-finished:
			t.Fatal("refresh did not finish cancellation")
		}
	}
	state, err := app.store.Load()
	must(t, err)
	verify(t, !state.Subscriptions[0].UpdatedAt.IsZero() && state.Subscriptions[1].UpdatedAt.IsZero(), "cancellation lost completed work or saved unfinished work: %+v", state.Subscriptions)
}

func TestRefreshOrdering(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := "B"
		if r.URL.Path == "/a" {
			name = "A2"
			if calls.Add(1) == 1 {
				name = "A1"
			}
		} else {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls#"+name)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	app := testCore(t, &fakeEngine{}, store.State{Subscriptions: []store.Subscription{
		{ID: "a", URL: server.URL + "/a"},
		{ID: "b", URL: server.URL + "/b"},
	}})
	_, updates, cancelWatch := app.Watch()
	defer cancelWatch()
	done := make(chan error, 1)
	go func() { done <- app.RefreshSubscriptions(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("refresh did not start")
	}
	must(t, app.SetCollapsed(ctx, "b", new(true)))
	for app.Snapshot().Subscriptions[0].Refreshing {
		select {
		case <-updates:
		case <-ctx.Done():
			t.Fatal("a waited for b before finishing")
		}
	}
	verify(t, app.Snapshot().Subscriptions[1].Refreshing, "b finished early")
	must(t, app.RefreshSubscriptions(ctx, "a"))
	close(release)
	select {
	case err := <-done:
		must(t, err)
	case <-ctx.Done():
		t.Fatal("refresh did not finish")
	}
	state, err := app.store.Load()
	must(t, err)
	verify(t, len(state.Subscriptions[0].Nodes) != 0 && len(state.Subscriptions[1].Nodes) != 0 &&
		state.Subscriptions[0].Nodes[0].Name == "A2" && state.Subscriptions[1].Nodes[0].Name == "B" && calls.Load() == 2, "stale refresh overwrote newer result: %+v", state.Subscriptions)
	subs := app.Snapshot().Subscriptions
	verify(t, !state.Subscriptions[0].Collapsed && state.Subscriptions[1].Collapsed && !subs[0].Refreshing && !subs[1].Refreshing, "refresh lost concurrent mutation or remained active")
}
