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
	"sync/atomic"
	"testing"
	"time"

	sbox "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/option"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/parser"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testConfig(t *testing.T, node domain.Node) outbound.Config {
	t.Helper()
	config, _, err := outbound.Prepare(node)
	must(t, err)
	return config
}

func startTestBox(t *testing.T, ctx context.Context, options option.Options) *sbox.Box {
	t.Helper()
	instance, err := startBox(ctx, options)
	must(t, err)
	t.Cleanup(func() { _ = instance.Close() })
	return instance
}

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
	must(t, err)
	settings, _ := (domain.Settings{}).Normalize()
	settings.Port = listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	nodes, _, err := parser.ParseSubscription([]byte(firstProxy.URL + "#first\n" + secondProxy.URL + "#second"))
	must(t, err)
	first, second := nodes[0], nodes[1]
	first.ID, second.ID = "first", "second"
	box := New(t.Context(), "").(*box)
	defer func() { _ = box.Stop() }()
	must(t, box.Apply(t.Context(), Spec{Node: first, Settings: settings}))
	pending := settings
	pending.DNSHijack = "off"
	must(t, box.Apply(t.Context(), Spec{Node: first, Settings: pending}))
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
		must(t, err)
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
		must(t, box.Apply(t.Context(), Spec{Node: second, Settings: settings}))
		if nodeID != first.ID && proxy.current.Load() != previous {
			t.Fatal("changing only the node ID replaced the active proxy")
		}
		request()
	}
	if box.inst != instance || firstCalls.Load() != 1 || secondCalls.Load() != 2 {
		t.Fatalf("node switch used wrong proxy: first=%d, second=%d", firstCalls.Load(), secondCalls.Load())
	}
	broken := second
	broken.Auth.UUID = "11111111-1111-1111-1111-111111111111"
	broken.Reality = &domain.Reality{PublicKey: "invalid-key"}
	for _, protocol := range []domain.Proto{"unknown", domain.VLESS} {
		broken.Protocol = protocol
		if err := box.Apply(t.Context(), Spec{Node: broken, Settings: settings}); err == nil {
			t.Fatal("invalid node switch succeeded")
		}
		request()
	}
	activeKey := outbound.ConfigKey(second)
	if box.node != activeKey || secondCalls.Load() != 4 {
		t.Fatal("failed node switch lost the working proxy")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := box.Apply(canceled, Spec{Node: first, Settings: settings}); !errors.Is(err, context.Canceled) || box.node != activeKey {
		t.Fatalf("canceled switch: %v", err)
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
	must(t, err)
	holdNodes[0].ID = "hold"
	must(t, box.Apply(t.Context(), Spec{Node: holdNodes[0], Settings: settings}))
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(settings.Port)))
	must(t, err)
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "CONNECT example.test:80 HTTP/1.1\r\nHost: example.test:80\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	must(t, err)
	_ = resp.Body.Close()
	_, _ = io.WriteString(conn, "x")
	<-ready
	must(t, box.Apply(t.Context(), Spec{Node: second, Settings: settings}))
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
	results := make([]Result, len(nodes))
	must(t, New(t.Context(), "").Probe(t.Context(), nodes, settings, func(i int, result Result) {
		results[i] = result
	}))
	if !results[0].Alive || calls.Load() != 1 {
		t.Fatalf("probe results: %+v, proxy calls=%d", results, calls.Load())
	}
	for i, result := range results[1:] {
		if result.Alive || result.Duration != 0 || result.Failure == "" || result.Error == "" {
			t.Errorf("failed node %s: %+v", nodes[i+1].ID, result)
		}
	}
}

func TestSourceRouting(t *testing.T) {
	for raw, want := range map[string]string{
		"SRC:192.168.230.2":     "src:192.168.230.2/32",
		"src:192.168.230.42/24": "src:192.168.230.0/24",
		"src:2001:db8::1":       "src:2001:db8::1/128",
		"192.168.230.2":         "192.168.230.2/32",
	} {
		got, err := domain.ParseRule(raw)
		if err != nil || got != want {
			t.Errorf("%q: %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"src:", "src:example.org", "src:192.168.1.1/33", "src:fe80::1%eth0"} {
		if _, err := domain.ParseRule(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, action := range []option.RuleAction{toDirect, toProxy, reject} {
		rules := match([]string{"src:192.168.230.2/32", "203.0.113.0/24"}, action)
		var source, destination bool
		for _, rule := range rules {
			r := rule.DefaultOptions
			if r.Action != action.Action || r.RouteOptions.Outbound != action.RouteOptions.Outbound {
				t.Errorf("unexpected action: %+v", r.RuleAction)
			}
			switch {
			case len(r.SourceIPCIDR) == 1 && r.SourceIPCIDR[0] == "192.168.230.2/32" && len(r.IPCIDR) == 0:
				source = true
			case len(r.IPCIDR) == 1 && r.IPCIDR[0] == "203.0.113.0/24" && len(r.SourceIPCIDR) == 0:
				destination = true
			}
		}
		if len(rules) != 2 || !source || !destination {
			t.Fatalf("expected independent source and destination rules, got %+v", rules)
		}
	}
}

func TestRuleSetDetour(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.Direct = []string{"geoip:private"}

	for mode, want := range map[string]string{"proxy all": tagProxy, "direct all": ""} {
		settings.Mode = mode
		options := build(outbound.Config{}, settings, "", false)
		if options.Experimental != nil || len(options.Route.RuleSet) != 1 {
			t.Fatal("expected one remote rule-set without a disk cache")
		}
		if got := options.Route.RuleSet[0].RemoteOptions.HTTPClient.Detour; got != want {
			t.Errorf("%s: rule-set detour = %q, want %q", mode, got, want)
		}
	}
}
