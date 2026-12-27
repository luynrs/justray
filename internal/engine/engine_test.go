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
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	sbox "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"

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

func verify(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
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
	prev, _ := (domain.Settings{}).Normalize()
	check := func(name string, change func(*domain.Settings), want bool) {
		t.Helper()
		next := prev
		change(&next)
		verify(t, rebuilds(prev, next, true) == want, "%s change: rebuilds=%v, want %v", name, !want, want)
	}
	check("port", func(next *domain.Settings) { next.Port++ }, true)
	check("DNS", func(next *domain.Settings) { next.DNS = "1.1.1.1" }, true)
	check("DNS hijack", func(next *domain.Settings) { next.DNSHijack = "off" }, true)
	check("routing", func(next *domain.Settings) { next.Mode = "direct all" }, true)
	check("rules", func(next *domain.Settings) { next.Block = []string{"example.test"} }, true)
	check("probe", func(next *domain.Settings) { next.ProbeURL = "https://example.test/check" }, false)
	check("refresh", func(next *domain.Settings) { next.RefreshEvery++ }, false)
	check("display", func(next *domain.Settings) { next.Emoji = "on" }, false)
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
	verify(t, rebuilds(box.settings, pending, true), "enabling TUN would reuse stale DNS hijack rules")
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
		verify(t, resp.StatusCode == http.StatusNoContent, "proxy status: %s", resp.Status)
	}
	request()
	instance := box.inst
	proxy := box.proxy()
	for _, nodeID := range []string{first.ID, second.ID} {
		prev := proxy.Selected("tcp").(*nodeRuntime)
		closed := false
		release := prev.AttachConnection(common.Closer(func() error { closed = true; return nil }))
		second.ID = nodeID
		must(t, box.Apply(t.Context(), Spec{Node: second, Settings: settings}))
		late := prev.AttachConnection(io.NopCloser(nil))
		release()
		verify(t, prev.ctx.Err() == nil && closed == (nodeID != first.ID), "switch to %s: connection closed = %v, outbound error = %v", nodeID, closed, prev.ctx.Err())
		late()
		if nodeID == first.ID {
			select {
			case <-prev.ctx.Done():
			case <-time.After(2 * time.Second):
				t.Fatal("last connection did not release its outbound")
			}
		} else if proxy.current.Load() != prev {
			t.Fatal("changing only the node ID replaced the active proxy")
		}
		request()
	}
	verify(t, box.inst == instance && firstCalls.Load() == 1 && secondCalls.Load() == 2, "node switch used wrong proxy: first=%d, second=%d", firstCalls.Load(), secondCalls.Load())
	broken := second
	broken.Auth.UUID = "11111111-1111-1111-1111-111111111111"
	broken.Reality = &domain.Reality{PublicKey: "invalid-key"}
	rejectBroken := func(protocol domain.Proto) {
		t.Helper()
		broken.Protocol = protocol
		err := box.Apply(t.Context(), Spec{Node: broken, Settings: settings})
		verify(t, err != nil, "invalid node switch succeeded")
		request()
	}
	rejectBroken("unknown")
	rejectBroken(domain.VLESS)
	activeKey := outbound.ConfigKey(second)
	verify(t, box.configKey == activeKey && secondCalls.Load() == 4, "failed node switch lost the working proxy")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	err = box.Apply(canceled, Spec{Node: first, Settings: settings})
	verify(t, errors.Is(err, context.Canceled) && box.configKey == activeKey, "canceled switch: %v", err)
	holdClosed := make(chan struct{})
	holdProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, stream, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(); close(holdClosed) }()
		_, _ = stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = stream.Flush()
		_, _ = io.Copy(conn, stream.Reader)
	}))
	defer holdProxy.Close()
	holdNodes, _, err := parser.ParseSubscription([]byte(holdProxy.URL + "#hold"))
	must(t, err)
	holdNodes[0].ID = "hold"
	must(t, box.Apply(t.Context(), Spec{Node: holdNodes[0], Settings: settings}))
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(settings.Port)))
	must(t, err)
	defer func() { _ = conn.Close() }()
	must(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
	_, err = io.WriteString(conn, "CONNECT example.test:80 HTTP/1.1\r\nHost: example.test:80\r\n\r\n")
	must(t, err)
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	must(t, err)
	_ = resp.Body.Close()
	echo := func() {
		t.Helper()
		_, err := io.WriteString(conn, "x")
		must(t, err)
		b, err := reader.ReadByte()
		verify(t, err == nil && b == 'x', "tunnel echo: %q, %v", b, err)
	}
	echo()
	holdRuntime := proxy.current.Load()
	refreshed := first
	refreshed.ID = holdNodes[0].ID
	must(t, box.Apply(t.Context(), Spec{Node: refreshed, Settings: settings}))
	idle := proxy.current.Load()
	refreshed.Auth = domain.Auth{Username: "test", Password: "updated"}
	must(t, box.Apply(t.Context(), Spec{Node: refreshed, Settings: settings}))
	verify(t, idle.ctx.Err() != nil, "refresh did not release idle outbound")
	synctest.Test(t, func(*testing.T) {
		closed := make(chan struct{})
		release := idle.AttachConnection(common.Closer(func() error { closed <- struct{}{}; return nil }))
		<-closed
		release()
	})
	echo()
	must(t, box.Apply(t.Context(), Spec{Node: second, Settings: settings}))
	select {
	case <-holdClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("hotswap did not interrupt active connection")
	}
	verify(t, holdRuntime.ctx.Err() != nil, "node switch did not release the previous outbound")
	verify(t, box.inst == instance, "hotswap rebuilt box instance")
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
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failed.Close()
	nodes := []domain.Node{
		{ID: "working", Protocol: domain.HTTP, Server: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port},
		{ID: "bad gateway", Protocol: domain.HTTP, Server: "127.0.0.1", Port: failed.Listener.Addr().(*net.TCPAddr).Port},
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
	verify(t, results[0].Alive && calls.Load() == 1, "probe results: %+v, proxy calls=%d", results, calls.Load())
	for i, result := range results[1:] {
		if result.Alive || result.Duration != 0 || result.Failure == "" || result.Error == "" {
			t.Errorf("failed node %s: %+v", nodes[i+1].ID, result)
		}
	}
}

func TestRuleGroups(t *testing.T) {
	var settings domain.Settings
	settings.Direct = []string{
		"geosite:category-games", "*media*", "*.example.org", "src:192.0.2.1", "2001:db8::1", "/bin/app", "app.exe",
	}
	want := []option.RawDefaultRule{
		{ProcessName: []string{"app.exe"}},
		{ProcessPath: []string{"/bin/app"}},
		{IPCIDR: []string{"2001:db8::1/128"}},
		{SourceIPCIDR: []string{"192.0.2.1/32"}},
		{DomainSuffix: []string{".example.org"}},
		{DomainKeyword: []string{"media"}},
		{RuleSet: []string{"geosite-category-games"}},
	}
	got := rules(settings)
	verify(t, len(got) == len(want)+1, "expected sniff and %d direct rules, got %d rules", len(want), len(got))
	for i, match := range want {
		rule := got[i+1].DefaultOptions
		if rule.RouteOptions.Outbound != tagDirect || !reflect.DeepEqual(rule.RawDefaultRule, match) {
			t.Errorf("direct rule %d: %+v, want %+v", i, rule, match)
		}
	}
}

func TestRuleSetDetour(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.Block = []string{"geoip:private"}
	settings.Direct = []string{"geoip:private"}
	checkDetour := func(mode, want string) {
		t.Helper()
		settings.Mode = mode
		options := build(outbound.Config{}, settings, "", false)
		verify(t, options.Experimental == nil && len(options.Route.RuleSet) == 1, "expected one remote rule-set without a disk cache")
		verify(t, options.Route.RuleSet[0].RemoteOptions.HTTPClient.Detour == want, "%s: rule-set detour = %q, want %q", mode, options.Route.RuleSet[0].RemoteOptions.HTTPClient.Detour, want)
	}
	checkDetour("proxy all", tagProxy)
	checkDetour("direct all", "")
	options := build(outbound.Config{}, settings, filepath.Join("config", "logs", "engine.log"), false)
	verify(t, options.Experimental != nil && options.Experimental.CacheFile != nil &&
		options.Experimental.CacheFile.Path == filepath.Join("config", "cache.db"), "rule-set cache path: %+v", options.Experimental)
}
