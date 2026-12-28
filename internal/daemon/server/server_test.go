package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/core"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
	"github.com/luynrs/justray/internal/version"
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

func openDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	return db
}

func listen(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	must(t, err)
	t.Cleanup(func() { must(t, listener.Close()) })
	return listener
}

func TestSnapshotTimeout(t *testing.T) {
	listener := listen(t, filepath.Join(t.TempDir(), "daemon.sock"))
	client := ipc.New(listener.Addr().String())
	client.QuickTimeout = ipc.Poll
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if json.NewDecoder(conn).Decode(new(ipc.Request)) == nil {
			time.Sleep(2 * ipc.Poll)
			_ = reply(conn, ipc.Snapshot{Nodes: []ipc.Node{{NodeID: "last"}}}, nil)
		}
	}()
	s, err := client.Snapshot(t.Context())
	must(t, err)
	verify(t, len(s.Nodes) == 1 && s.Nodes[0].NodeID == "last", "incomplete snapshot: %+v", s.Nodes)
}

func testServer(t *testing.T, socket string) (*ipc.Client, *store.DB) {
	t.Helper()
	dir := filepath.Dir(socket)
	db := openDB(t, dir)
	app, err := core.New(t.Context(), db, connection.New(t.Context(), dir, nil), subscription.New(t.Context()))
	must(t, err)
	t.Cleanup(app.Shutdown)
	listener := listen(t, socket)
	server := New(t.Context(), app)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.cancel(nil)
		must(t, <-done)
	})
	return ipc.New(socket), db
}

func TestWatchLifecycle(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")
	client, db := testServer(t, socket)
	updates := make(chan ipc.Snapshot, 8)
	var watchErr error
	go func() {
		watchErr = client.Watch(t.Context(), func(s ipc.Snapshot) { updates <- s })
		close(updates)
	}()
	read := func() ipc.Snapshot {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case snapshot, ok := <-updates:
				if !ok {
					t.Fatalf("watch closed early: %v", watchErr)
				}
				if !snapshot.Status.Busy {
					return snapshot
				}
			case <-deadline:
				t.Fatal("watch did not deliver a completed snapshot")
			}
		}
	}
	initial := read()
	verify(t, initial.Settings.Port == domain.DefaultPort && !initial.Status.Connected, "initial snapshot: %+v", initial)

	rejectVersion := func(ver string) {
		t.Helper()
		conn, err := net.Dial("unix", socket)
		must(t, err)
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		err = json.NewEncoder(conn).Encode(ipc.Request{
			Version: ver, Method: "SetTun", Arguments: ipc.Arguments{Tun: new(true)},
		})
		var resp ipc.Response[any]
		if err == nil {
			err = json.NewDecoder(conn).Decode(&resp)
		}
		_ = conn.Close()
		verify(t, err == nil && !resp.Success && resp.Version == version.Version && resp.Error != nil && errors.Is(resp.Error, ipc.ErrVersion), "version %q: %+v, %v", ver, resp, err)
	}
	rejectVersion("")
	rejectVersion(version.Version + "-other")
	got, err := client.Snapshot(t.Context())
	verify(t, err == nil && !got.Status.Tun, "rejected request changed state: %+v, %v", got, err)

	const link = "vless://uuid@127.0.0.1:443?security=tls&type=xhttp"
	first, err := client.AddSubscription(t.Context(), link)
	must(t, err)
	s := read()
	verify(t, len(s.Nodes) == 1 && first.AddedNodeID != "" && s.Nodes[0].NodeID == first.AddedNodeID &&
		s.Nodes[0].SubscriptionID == first.SubscriptionID && s.Nodes[0].Transport == "xhttp", "subscription snapshot: %+v, added %+v", s.Nodes, first)
	must(t, client.SetCollapsed(t.Context(), first.SubscriptionID, nil))
	s = read()
	verify(t, len(s.Subscriptions) == 1 && s.Subscriptions[0].Collapsed, "collapse toggle: %+v", s.Subscriptions)
	must(t, client.SetCollapsed(t.Context(), first.SubscriptionID, nil))
	s = read()
	verify(t, len(s.Subscriptions) == 1 && !s.Subscriptions[0].Collapsed, "collapse toggle: %+v", s.Subscriptions)
	second, err := client.AddSubscription(t.Context(), link)
	must(t, err)
	s = read()
	verify(t, len(s.Nodes) == 2 && second.AddedNodeID != first.AddedNodeID && s.Nodes[1].NodeID == second.AddedNodeID, "duplicate link snapshot: %+v", s.Nodes)
	must(t, client.SetTun(t.Context(), true))
	snapshot := read()
	verify(t, snapshot.Status.Tun, "missing TUN update")

	withRules := snapshot.Settings
	withRules.Direct, withRules.Proxy = []string{"example.org"}, nil
	must(t, client.SetSettings(t.Context(), snapshot.Settings, withRules))
	s = read()
	verify(t, s.Settings.Equal(withRules), "saved rules: %+v", s.Settings)
	updated := withRules
	updated.DNS = "1.1.1.1"
	updated.Details = domain.Details{Address: "off", Transport: "on", Protocol: "off"}
	err = client.SetSettings(t.Context(), snapshot.Settings, updated)
	verify(t, err != nil, "accepted settings based on outdated rules")
	s = read()
	verify(t, s.Settings.Equal(withRules), "stale edit changed settings: %+v", s.Settings)
	must(t, client.SetSettings(t.Context(), withRules, updated))
	s = read()
	verify(t, s.Settings.Equal(updated), "saved settings snapshot: %+v", s.Settings)
	rejectDetails := func(details domain.Details) {
		t.Helper()
		bad := updated
		bad.Details = details
		err := client.SetSettings(t.Context(), updated, bad)
		verify(t, err != nil, "invalid node details accepted: %+v", details)
	}
	rejectDetails(domain.Details{Address: "invalid", Transport: "on", Protocol: "off"})
	rejectDetails(domain.Details{Address: "off", Transport: "invalid", Protocol: "off"})
	rejectDetails(domain.Details{Address: "off", Transport: "on", Protocol: "invalid"})
	saved, err := db.Load()
	must(t, err)
	verify(t, saved.Settings.Details == updated.Details && saved.Settings.DNS == updated.DNS, "persisted settings: %+v", saved.Settings)
	must(t, client.Shutdown(t.Context()))
	select {
	case _, ok := <-updates:
		if ok {
			t.Fatal("invalid settings notified watchers")
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not close Watch")
	}
}

type refreshTransport func(*http.Request) (*http.Response, error)

func (r refreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return r(req)
}

func sendRequest(ctx context.Context, server *Server, req ipc.Request) error {
	client, daemon := net.Pipe()
	defer func() { _ = client.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	server.slots <- struct{}{}
	go server.handle(daemon)
	req.Version = version.Version
	if err := json.NewEncoder(client).Encode(req); err != nil {
		return err
	}
	var resp ipc.Response[any]
	err := json.NewDecoder(client).Decode(&resp)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}

func TestSubscriptionRefresh(t *testing.T) {
	var body atomic.Value
	first, second := "trojan://secret@example.com:443#first", "trojan://secret@example.com:443#second"
	body.Store(first + "\n" + second)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer source.Close()
	client, db := testServer(t, filepath.Join(t.TempDir(), "daemon.sock"))
	sub, err := client.AddSubscription(t.Context(), source.URL)
	must(t, err)
	verify(t, sub.Refreshable && sub.AddedNodeID == "", "subscription treated as a share link: %+v", sub)
	saved := func() store.Subscription {
		t.Helper()
		state, err := db.Load()
		must(t, err)
		return state.Subscriptions[0]
	}
	refresh := func(content string) store.Subscription {
		t.Helper()
		body.Store(content)
		must(t, client.RefreshSubscriptions(t.Context(), sub.SubscriptionID))
		return saved()
	}
	prev := saved().Nodes
	verify(t, len(prev) == 2 && prev[0].ID != prev[1].ID, "duplicate links were merged or given the same ID")
	next := refresh(second + "\n" + first).Nodes
	verify(t, len(next) == 2 && next[0].ID == prev[1].ID && next[1].ID == prev[0].ID, "refresh did not preserve separate IDs across reordering")
	renamed := refresh(first + "-renamed\n" + second + "\n" + second).Nodes
	verify(t, len(renamed) == 3 && renamed[0].ID == prev[0].ID && renamed[1].ID == prev[1].ID &&
		renamed[2].ID != "" && renamed[2].ID != prev[0].ID && renamed[2].ID != prev[1].ID, "renaming and duplicating nodes did not preserve exact matches")
	const unsupported = "vless://uuid@example.com:443?type=quic"
	partial := refresh(base64.StdEncoding.EncodeToString([]byte(first + "\n" + unsupported)))
	verify(t, len(partial.Nodes) == 1 && partial.Nodes[0].Name == "first" && partial.Warning != "", "partial refresh: %+v", partial)
	s, err := client.Snapshot(t.Context())
	verify(t, err == nil && s.Subscriptions[0].Warning == partial.Warning, "partial refresh warning is missing from IPC: %+v, %v", s.Subscriptions, err)
	body.Store(unsupported)
	err = client.RefreshSubscriptions(t.Context(), sub.SubscriptionID)
	verify(t, err != nil && reflect.DeepEqual(saved(), partial), "failed refresh did not preserve the previous subscription")
	clean := refresh(first)
	verify(t, clean.Warning == "", "clean refresh kept the old warning: %q", clean.Warning)
	_, err = client.AddSubscription(t.Context(), source.URL)
	must(t, err)
	body.Store(second)
	must(t, client.RefreshSubscriptions(t.Context(), sub.SubscriptionID))
	snapshot, err := client.Snapshot(t.Context())
	must(t, err)
	verify(t, len(snapshot.Nodes) == 2 && snapshot.Nodes[0].Name == "second" && snapshot.Nodes[1].Name == "first", "selected refresh changed the wrong subscriptions: %+v", snapshot.Nodes)
	must(t, client.RefreshSubscriptions(t.Context(), ""))
	snapshot, err = client.Snapshot(t.Context())
	must(t, err)
	verify(t, len(snapshot.Nodes) == 2 && snapshot.Nodes[0].Name == "second" && snapshot.Nodes[1].Name == "second", "refresh all missed a subscription: %+v", snapshot.Nodes)
	link := source.URL + "/feed#"
	link += strings.Repeat("<", (4<<20)-len(link))
	_, err = client.AddSubscription(t.Context(), link)
	must(t, err)
	state, err := db.Load()
	must(t, err)
	verify(t, len(state.Subscriptions) == 3 && state.Subscriptions[2].URL == link, "escaped URL did not survive import")
}

func TestSharedRefresh(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	must(t, db.SaveSubscriptions(store.State{Subscriptions: []store.Subscription{
		{ID: "feed", URL: "https://example.com/sub"},
	}}, "feed"))
	app, err := core.New(t.Context(), db, connection.New(t.Context(), dir, nil), subscription.New(t.Context()))
	must(t, err)
	synctest.Test(t, func(t *testing.T) {
		defer app.Shutdown()
		server := New(t.Context(), app)
		const first = "trojan://secret@example.com:443#first"
		started, release := make(chan context.Context, 1), make(chan struct{})
		prev := http.DefaultTransport
		defer func() { http.DefaultTransport = prev }()
		http.DefaultTransport = refreshTransport(func(req *http.Request) (*http.Response, error) {
			started <- req.Context()
			select {
			case <-release:
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(first))}, nil
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		ownerCtx, cancelOwner := context.WithCancel(ctx)
		defer cancelOwner()
		req := ipc.Request{Method: "RefreshSubscriptions", Arguments: ipc.Arguments{SubscriptionID: "feed"}}
		done := make(chan error, 1)
		go func() { done <- sendRequest(ownerCtx, server, req) }()
		providerCtx := <-started
		_, updates, stopWatch := app.Watch()
		defer stopWatch()
		followerDone := make(chan error, 1)
		go func() { followerDone <- sendRequest(ctx, server, req) }()
		synctest.Wait()
		select {
		case <-updates:
			t.Fatal("joining the pending refresh notified watchers")
		default:
		}
		err := sendRequest(ctx, server, ipc.Request{
			Method: "SetCollapsed", Arguments: ipc.Arguments{SubscriptionID: "feed", Collapsed: new(true)},
		})
		verify(t, err == nil, "mutation blocked on refresh: %v", err)
		cancelOwner()
		synctest.Wait()
		err = <-done
		verify(t, errors.Is(err, context.Canceled), "canceled refresh: %v", err)
		verify(t, providerCtx.Err() == nil, "canceled owner stopped the shared HTTP request")
		close(release)
		must(t, <-followerDone)
		snapshot := app.Snapshot()
		verify(t, len(snapshot.Nodes) == 1 && snapshot.Nodes[0].Name == "first" &&
			!snapshot.Subscriptions[0].Refreshing && snapshot.Subscriptions[0].Collapsed, "refresh lost a concurrent change: %+v", snapshot)
	})
}

type switchEngine struct {
	running bool
	failTun error
}

func (f *switchEngine) Apply(_ context.Context, spec engine.Spec) error {
	if spec.Tun && f.failTun != nil {
		f.running = false
		return f.failTun
	}
	f.running = true
	return nil
}

func (f *switchEngine) Stop() error {
	f.running = false
	return nil
}

func (f *switchEngine) Running() bool { return f.running }

func (f *switchEngine) Probe(context.Context, []domain.Node, domain.Settings, func(int, engine.Result)) error {
	return errors.New("unexpected probe")
}

func TestSwitch(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	must(t, db.SaveSubscriptions(store.State{Subscriptions: []store.Subscription{{
		ID: "sub",
		Nodes: []domain.Node{
			{ID: "a", Name: "A", Server: "a.example"},
			{ID: "b", Name: "B", Server: "b.example"},
		},
	}}}, "sub"))
	socket := filepath.Join(dir, "daemon.sock")
	listener := listen(t, socket)
	client := ipc.New(socket)
	client.QuickTimeout = 5 * time.Second
	a := domain.NodeRef{SubscriptionID: "sub", NodeID: "a"}
	b := domain.NodeRef{SubscriptionID: "sub", NodeID: "b"}
	tun := true
	var app *core.Core
	start := func(target domain.NodeRef, failTun error) (<-chan error, func()) {
		t.Helper()
		var err error
		app, err = core.New(t.Context(), db, connection.New(t.Context(), dir, func(context.Context, string) engine.Engine {
			return &switchEngine{failTun: failTun}
		}), subscription.New(t.Context()))
		must(t, err)
		if err := app.Restore(target, nil); err != nil {
			if !errors.Is(err, ipc.ErrElevate) {
				t.Fatal(err)
			}
			must(t, app.Restore(domain.NodeRef{}, os.ErrPermission))
		}
		server := New(t.Context(), app)
		done := make(chan error, 1)
		go func() { done <- server.Serve(listener); close(done) }()
		stop := func() {
			server.cancel(nil)
			if err := <-done; err != nil {
				t.Error(err)
			}
			server.core.Shutdown()
		}
		t.Cleanup(stop)
		return done, stop
	}
	restart := func(done <-chan error, want domain.NodeRef) domain.NodeRef {
		t.Helper()
		select {
		case err := <-done:
			request, ok := err.(*core.ElevationRequired)
			if !ok || request.Target != want {
				t.Fatalf("restart request: got %#v, want %+v", err, want)
			}
			return request.Target
		case <-time.After(time.Second):
			t.Fatal("daemon did not request elevation")
			return domain.NodeRef{}
		}
	}
	check := func(ref domain.NodeRef, mode store.Mode, switching bool) {
		t.Helper()
		state, err := db.Load()
		must(t, err)
		snapshot := app.Snapshot()
		if !switching {
			snapshot, err = client.Current(t.Context())
			must(t, err)
			verify(t, len(snapshot.Subscriptions) == 0 && len(snapshot.Nodes) == 1 && snapshot.Nodes[0].Ref() == ref, "current node: %+v", snapshot)
		}
		verify(t, state.Connected && state.Selected == ref && state.Mode == mode && snapshot.Selected == ref, "state=%+v snapshot=%+v", state, snapshot)
		if !switching {
			verify(t, snapshot.Status.Connected && snapshot.Status.NodeRef == ref && snapshot.Status.Tun == (mode == store.Tun), "state=%+v snapshot=%+v", state, snapshot)
		}
	}

	_, stop := start(domain.NodeRef{}, errors.New("elevation required"))
	must(t, client.Connect(t.Context(), a, nil))
	err := client.Connect(t.Context(), b, &tun)
	verify(t, err != nil && !errors.Is(err, ipc.ErrElevate), "ordinary switch failure was treated as elevation: %v", err)
	check(a, store.Proxy, false)
	err = client.SetTun(t.Context(), true)
	verify(t, err != nil && !errors.Is(err, ipc.ErrElevate), "ordinary TUN failure was treated as elevation: %v", err)
	check(a, store.Proxy, false)
	stop()

	permission := errors.Join(os.ErrPermission, errors.New("operation not permitted"))
	if !elevate.Needed(permission) {
		return
	}
	srv, stop := start(domain.NodeRef{}, permission)
	check(a, store.Proxy, false)
	err = client.Connect(t.Context(), b, &tun)
	verify(t, errors.Is(err, ipc.ErrElevate), "elevation request: %v", err)
	check(a, store.Proxy, true)
	target := restart(srv, b)
	_, err = app.Disconnect(t.Context())
	verify(t, errors.Is(err, context.Canceled), "accepted a conflicting command during handoff")
	stop()
	srv, stop = start(target, permission)
	check(a, store.Proxy, false)
	err = client.SetTun(t.Context(), true)
	verify(t, errors.Is(err, ipc.ErrElevate), "mode elevation request: %v", err)
	check(a, store.Proxy, true)
	target = restart(srv, a)
	stop()
	srv, stop = start(target, permission)
	check(a, store.Proxy, false)
	err = client.Connect(t.Context(), b, &tun)
	verify(t, errors.Is(err, ipc.ErrElevate), "elevation request: %v", err)
	target = restart(srv, b)
	stop()
	start(target, nil)
	check(b, store.Tun, false)
}
