package engine

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/parser"
)

func TestRebuilds(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	for name, change := range map[string]func(*domain.Settings){
		"port":       func(next *domain.Settings) { next.Port++ },
		"DNS":        func(next *domain.Settings) { next.DNS = "1.1.1.1" },
		"DNS hijack": func(next *domain.Settings) { next.DNSHijack = "off" },
		"routing":    func(next *domain.Settings) { next.Mode = "direct all" },
		"rules":      func(next *domain.Settings) { next.Block = []string{"example.test"} },
	} {
		changed := settings
		change(&changed)
		if !rebuilds(settings, changed, true) {
			t.Errorf("%s change did not restart the engine", name)
		}
	}
	for name, change := range map[string]func(*domain.Settings){
		"probe":   func(next *domain.Settings) { next.ProbeURL = "https://example.test/check" },
		"refresh": func(next *domain.Settings) { next.RefreshEvery++ },
		"display": func(next *domain.Settings) { next.Emoji = "on" },
	} {
		changed := settings
		change(&changed)
		if rebuilds(settings, changed, true) {
			t.Errorf("%s change restarted the engine", name)
		}
	}
}

func TestNodeSwitch(t *testing.T) {
	firstProxy, firstCalls := testHTTPProxy(t)
	defer firstProxy.Close()
	secondProxy, secondCalls := testHTTPProxy(t)
	defer secondProxy.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := (domain.Settings{}).Normalize()
	settings.Port = listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	nodes, _, err := parser.ParseSubscription([]byte(firstProxy.URL + "#first\n" + secondProxy.URL + "#second"))
	if err != nil {
		t.Fatal(err)
	}
	first, second := nodes[0], nodes[1]
	first.ID, second.ID = "first", "second"
	box := New(t.Context(), "").(*box)
	defer func() { _ = box.Stop() }()
	if err := box.Apply(t.Context(), Spec{Node: first, Settings: settings}); err != nil {
		t.Fatal(err)
	}
	pending := settings
	pending.DNSHijack = "off"
	if err := box.Apply(t.Context(), Spec{Node: first, Settings: pending}); err != nil {
		t.Fatal(err)
	}
	if !rebuilds(box.settings, pending, true) {
		t.Fatal("enabling TUN would reuse stale DNS hijack rules")
	}
	client := &http.Client{Transport: &http.Transport{
		Proxy:             http.ProxyURL(&url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(settings.Port))}),
		DisableKeepAlives: true,
	}}
	defer client.CloseIdleConnections()
	request := func() {
		t.Helper()
		resp, err := client.Head("http://example.test/")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("proxy status: %s", resp.Status)
		}
	}
	request()
	instance := box.inst
	proxy := box.proxy()
	for _, nodeID := range []string{first.ID, second.ID} {
		previous := proxy.current.Load()
		second.ID = nodeID
		if err := box.Apply(t.Context(), Spec{Node: second, Settings: settings}); err != nil {
			t.Fatal(err)
		}
		if nodeID != first.ID && proxy.current.Load() != previous {
			t.Fatal("changing only the node ID replaced the active proxy")
		}
		request()
	}
	if box.inst != instance || firstCalls.Load() != 1 || secondCalls.Load() != 2 {
		t.Fatalf("node switch used wrong proxy: first=%d, second=%d", firstCalls.Load(), secondCalls.Load())
	}
	broken := second
	broken.ID = "broken"
	broken.Reality = &domain.Reality{PublicKey: "invalid-key"}
	for _, protocol := range []domain.Proto{"unknown", domain.VLESS} {
		broken.Protocol = protocol
		if err := box.Apply(t.Context(), Spec{Node: broken, Settings: settings}); err == nil {
			t.Fatal("invalid node switch succeeded")
		}
		request()
	}
	if box.node.ID != second.ID || secondCalls.Load() != 4 {
		t.Fatal("failed node switch lost the working proxy")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := box.Apply(canceled, Spec{Node: first, Settings: settings}); !errors.Is(err, context.Canceled) || box.node.ID != second.ID {
		t.Fatalf("canceled switch: err=%v node=%s", err, box.node.ID)
	}

	ready := make(chan struct{})
	holdClosed := make(chan struct{})
	holdProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, stream, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(); close(holdClosed) }()
		_, _ = stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = stream.Flush()
		if _, err := stream.ReadByte(); err == nil {
			close(ready)
			_, _ = io.Copy(io.Discard, stream.Reader)
		}
	}))
	defer holdProxy.Close()
	holdNodes, _, err := parser.ParseSubscription([]byte(holdProxy.URL + "#hold"))
	if err != nil {
		t.Fatal(err)
	}
	holdNodes[0].ID = "hold"
	if err := box.Apply(t.Context(), Spec{Node: holdNodes[0], Settings: settings}); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(settings.Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "CONNECT example.test:80 HTTP/1.1\r\nHost: example.test:80\r\n\r\n")
	if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err != nil {
		t.Fatal(err)
	} else {
		_ = resp.Body.Close()
	}
	_, _ = io.WriteString(conn, "x")
	<-ready
	if err := box.Apply(t.Context(), Spec{Node: second, Settings: settings}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-holdClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("hotswap did not interrupt active connection")
	}
	if box.inst != instance {
		t.Fatal("hotswap rebuilt box instance")
	}
	request()
}

func testHTTPProxy(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		conn, stream, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		if err := stream.Flush(); err != nil {
			t.Error(err)
			return
		}
		if _, err := http.ReadRequest(stream.Reader); err != nil {
			t.Error(err)
			return
		}
		calls.Add(1)
		_, _ = stream.WriteString("HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n")
		_ = stream.Flush()
	}))
	return server, calls
}

func TestProbeEngine(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.ProbeURL = "http://example.test/"
	server, calls := testHTTPProxy(t)
	defer server.Close()
	nodes := []domain.Node{
		{ID: "working", Protocol: domain.HTTP, Server: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port},
		{ID: "valid", Protocol: domain.VLESS, Server: "127.0.0.1", Port: 9993, Auth: domain.Auth{UUID: "11111111-1111-1111-1111-111111111111"}},
		{ID: "invalid", Protocol: domain.VLESS, Server: "127.0.0.1", Port: 9994, Auth: domain.Auth{UUID: "11111111-1111-1111-1111-111111111111"}, Reality: &domain.Reality{PublicKey: "invalid-key"}},
		{
			ID: "wireguard", Protocol: domain.WG, Server: "127.0.0.1", Port: 51820,
			WireGuard: []byte(`{
				"private_key":"aGVsbG93b3JsZGhlbGxvd29ybGRoZWxsb3dvcmxkMTI=",
				"peer_public_key":"aGVsbG93b3JsZGhlbGxvd29ybGRoZWxsb3dvcmxkMTI=",
				"address":["10.0.0.2/32"]
			}`),
		},
	}
	results := make(map[string]Result)
	var mutex sync.Mutex
	if err := New(t.Context(), "").Probe(t.Context(), nodes, settings, func(index int, result Result) {
		mutex.Lock()
		defer mutex.Unlock()
		results[nodes[index].ID] = result
	}); err != nil {
		t.Errorf("node failures must not fail the probe: %v", err)
	}
	if len(results) != len(nodes) {
		t.Fatalf("expected %d results, got %d", len(nodes), len(results))
	}
	if !results["working"].Alive || calls.Load() != 1 || results["valid"].Alive || results["invalid"].Alive || results["wireguard"].Alive {
		t.Fatalf("probe results: %+v, proxy calls=%d", results, calls.Load())
	}
	for _, id := range []string{"valid", "invalid", "wireguard"} {
		if results[id].Alive || results[id].Duration != 0 || results[id].Failure == "" || results[id].Error == "" {
			t.Errorf("failed node %s: %+v", id, results[id])
		}
	}
}

func TestWireGuardRuleSetDirectDetour(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.Direct = []string{"geoip:private"}

	for proto, want := range map[domain.Proto]string{domain.WG: "direct", domain.HTTP: "proxy"} {
		options := build(domain.Node{Protocol: proto}, settings, "", false)
		if options.Experimental != nil || len(options.Route.RuleSet) != 1 {
			t.Fatalf("%s: expected one remote rule-set without a disk cache", proto)
		}
		if got := options.Route.RuleSet[0].RemoteOptions.HTTPClient.Detour; got != want {
			t.Errorf("%s rule-set detour = %q, want %q", proto, got, want)
		}
	}
}
