package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
)

func TestRefreshReality(t *testing.T) {
	const link = "vless://11111111-1111-1111-1111-111111111111@example.com:443?security=reality&pbk=pub&sid="
	var body atomic.Value
	set := func(nodes ...string) { body.Store(link + strings.Join(nodes, "\n"+link)) }
	set("1234#node", "abcd#node", "1111#split", "2222#merge", "3333#merge", "1111#both", "2222#both")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer server.Close()
	fake := &fakeEngine{}
	app := testCore(t, fake, store.State{})
	sub, err := app.AddSubscription(t.Context(), server.URL)
	must(t, err)
	prev := app.Snapshot()
	must(t, app.Connect(t.Context(), prev.Nodes[0].NodeID, sub.SubscriptionID, nil))
	prevIDs := make(map[string]bool)
	app.stMu.Lock()
	for _, n := range prev.Nodes {
		prevIDs[n.NodeID] = true
		app.probes[n.Ref()] = engine.Result{Alive: true}
	}
	app.stMu.Unlock()
	set("5678#node", "abcd#renamed", "4444#split", "5555#split", "6666#merge", "4444#both", "5555#both")
	must(t, app.RefreshSubscriptions(t.Context()))
	next := app.Snapshot()
	if !next.Status.Connected || next.Status.NodeRef != prev.Nodes[0].Ref() {
		t.Fatalf("refresh lost connection: %+v", next.Status)
	}
	if fake.spec.Node.Reality == nil || fake.spec.Node.Reality.ShortID != "5678" {
		t.Fatalf("refresh kept stale Reality options: %+v", fake.spec.Node.Reality)
	}
	if next.Nodes[0].Probed || !next.Nodes[1].Probed || next.Nodes[1].Ref() != prev.Nodes[1].Ref() {
		t.Fatal("only the renamed node should retain its probe")
	}
	for _, n := range next.Nodes[2:] {
		if n.NodeID == "" || prevIDs[n.NodeID] {
			t.Fatalf("ambiguous profile inherited an ID: %q", n.NodeID)
		}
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
	must(t, app.Connect(t.Context(), "n", "s", nil))
	status := app.Snapshot().Status
	disk := app.store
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
		if err := app.RefreshSubscriptions(t.Context()); !errors.Is(err, want) {
			t.Fatalf("refresh error: %v, want %v", err, want)
		}
		saved, err := disk.Load()
		must(t, err)
		if s := app.Snapshot(); s.Status != status || !s.Subscriptions[0].UpdatedAt.IsZero() ||
			saved.Subscriptions[0].Nodes[0].Auth != sub.Nodes[0].Auth || fake.spec.Node.Auth != sub.Nodes[0].Auth {
			t.Fatalf("failed refresh changed the active node: %+v", s)
		}
	}
	check(applyErr)
	applyErr = nil
	app.store.Dir = filepath.Join(disk.Dir, "missing")
	check(os.ErrNotExist)
	restoreErr = errors.New("restore failed")
	err := app.RefreshSubscriptions(t.Context())
	if !errors.Is(err, os.ErrNotExist) || !errors.Is(err, restoreErr) || app.Snapshot().Status.Error != restoreErr.Error() {
		t.Fatalf("lost write or rollback error: %v", err)
	}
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
	if s.Status.NodeName != "renamed" || fake.applies != 1 || !s.Nodes[0].Probing || s.Nodes[1].Probing || s.Nodes[1].Probed {
		t.Fatalf("refresh interrupted a rename or kept a stale probe: %+v", s)
	}
	must(t, app.Probe(ctx, "b", "n"))
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("changed node probe: %v", err)
	}
	if nodes := app.Snapshot().Nodes; !nodes[0].Alive || nodes[1].Duration != 12 {
		t.Fatalf("lost an unrelated result or overwrote the new one: %+v", nodes)
	}
}

func TestRefreshSelected(t *testing.T) {
	var fetched atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.UserAgent(), "justray/") {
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
	refreshErr := app.RefreshSubscriptions(t.Context(), "good", "bad", "missing")
	if refreshErr == nil {
		t.Fatalf("expected a refresh error, got %v", refreshErr)
	}
	state, err := app.store.Load()
	must(t, err)
	if len(state.Subscriptions[0].Nodes) != 1 || state.Subscriptions[0].UpdatedAt.IsZero() {
		t.Fatalf("successful refresh was not saved: %+v", state.Subscriptions[0])
	}
	if state.Subscriptions[1].Name != "original" || !state.Subscriptions[1].UpdatedAt.IsZero() || fetched.Load() {
		t.Fatalf("failed or unselected subscription changed: %+v", state.Subscriptions)
	}
	if state.Active != (domain.NodeRef{}) || app.Snapshot().Status.Connected {
		t.Fatalf("removed node remained connected: %+v", state.Active)
	}
}

func TestShutdownWaitsForRefreshWithoutOperationLock(t *testing.T) {
	app := testCore(t, &fakeEngine{}, store.State{})
	synctest.Test(t, func(t *testing.T) {
		refresh := make(chan struct{})
		app.refreshes["sub"] = &refreshCall{done: refresh}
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
		if app.opMu.TryLock() {
			app.opMu.Unlock()
		} else {
			t.Error("refresh cannot finish while shutdown holds the operation lock")
		}
		close(refresh)
		<-done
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
		{ID: "fast", URL: server.URL + "/fast"}, {ID: "slow", URL: server.URL + "/slow"},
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
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("refresh error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not stop")
	}
	finished := time.NewTimer(time.Second)
	defer finished.Stop()
	for app.Snapshot().Subscriptions[1].Refreshing {
		select {
		case <-updates:
		case <-finished.C:
			t.Fatal("refresh did not finish cancellation")
		}
	}
	if state, err := app.store.Load(); err != nil || state.Subscriptions[0].UpdatedAt.IsZero() ||
		!state.Subscriptions[1].UpdatedAt.IsZero() || app.Snapshot().Subscriptions[1].Refreshing {
		t.Fatalf("cancellation lost completed work or saved unfinished work: %+v, %v", state.Subscriptions, err)
	}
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
		{ID: "a", URL: server.URL + "/a"}, {ID: "b", URL: server.URL + "/b"},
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
	mutated := make(chan error, 1)
	go func() { mutated <- app.SetCollapsed(t.Context(), "b", new(true)) }()
	select {
	case err := <-mutated:
		must(t, err)
	case <-time.After(time.Second):
		t.Fatal("mutation blocked on refresh I/O")
	}
	for app.Snapshot().Subscriptions[0].UpdatedAt.IsZero() || app.Snapshot().Subscriptions[0].Refreshing {
		select {
		case <-updates:
		case <-ctx.Done():
			t.Fatal("a waited for b before finishing")
		}
	}
	if !app.Snapshot().Subscriptions[1].Refreshing {
		t.Fatal("b finished early")
	}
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
	if len(state.Subscriptions[0].Nodes) == 0 || len(state.Subscriptions[1].Nodes) == 0 || state.Subscriptions[0].Nodes[0].Name != "A2" || state.Subscriptions[1].Nodes[0].Name != "B" || calls.Load() != 2 {
		t.Fatalf("stale refresh overwrote newer result: %+v", state.Subscriptions)
	}
	if len(state.Collapsed) != 1 || state.Collapsed[0] != "b" || app.Snapshot().Subscriptions[0].Refreshing || app.Snapshot().Subscriptions[1].Refreshing {
		t.Fatal("refresh lost concurrent mutation or remained active")
	}
}
