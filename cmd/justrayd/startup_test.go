package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	sbox "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/adapter/endpoint"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/adapter/outbound"
	boxservice "github.com/sagernet/sing-box/adapter/service"
	"github.com/sagernet/sing-box/dns"
	"github.com/sagernet/sing-box/dns/transport/local"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/direct"
	"github.com/sagernet/sing-box/protocol/hysteria2"
	"github.com/sagernet/sing-box/protocol/wireguard"
	"github.com/sagernet/sing/common/json"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
)

func TestStartup(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if output, err := exec.Command("go", "-C", "../..", "build", "-trimpath", "-tags=with_quic,with_utls,with_gvisor,with_xhttp,with_awg,badlinkname", "-ldflags=-s -w", "-o", bin+string(os.PathSeparator), "./cmd/justray", "./cmd/justrayd").CombinedOutput(); err != nil {
		t.Fatalf("build: %s, %v", output, err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := testDir(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	must(t, os.WriteFile(ipc.Config(dir), fmt.Appendf(nil, `{"general":{"log_level":"info"},"connection":{"port":%d}}`, port), 0o600))
	client := ipc.New(ipc.Socket(dir))
	invoke := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, filepath.Join(bin, "justray"), args...).CombinedOutput()
	}
	run := func(args ...string) string {
		t.Helper()
		output, err := invoke(args...)
		if err != nil {
			t.Fatalf("%v: %s, %v", args, output, err)
		}
		return string(output)
	}
	fails := func(want string, args ...string) {
		t.Helper()
		output, err := invoke(args...)
		if err == nil || !bytes.Contains(output, []byte(want)) {
			t.Fatalf("%v: expected %q, got %s, %v", args, want, output, err)
		}
	}
	t.Cleanup(func() { _ = client.Shutdown(context.Background()) })
	start := func() <-chan struct{} {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "justrayd"))
		cmd.Stderr = t.Output()
		must(t, cmd.Start())
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
		return done
	}
	ready := func(connected bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		snapshot, err := client.Snapshot(ctx)
		for err != nil {
			if ctx.Err() != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			snapshot, err = client.Snapshot(ctx)
		}
		if snapshot.Status.Connected != connected {
			t.Fatalf("connection: %+v", snapshot.Status)
		}
	}
	must(t, os.Remove(filepath.Dir(ipc.Socket(dir))))
	run("down")
	fails("regex", "up", "--regex")
	fails("regex", "probe", "-r", "[")
	if _, err := os.Stat(filepath.Dir(ipc.Socket(dir))); !os.IsNotExist(err) {
		t.Fatalf("unexpected IPC directory: %v", err)
	}
	stopped := exec.Command(filepath.Join(bin, "justray"), "stop")
	if output, err := stopped.CombinedOutput(); err == nil || stopped.ProcessState.ExitCode() != 2 {
		t.Fatalf("stop without daemon: %s, %v", output, err)
	}
	run("sub", "add", "socks://127.0.0.1:19090#fixture")
	added := run("sub", "add", "socks://127.0.0.1:19091#DE")
	if s, err := client.Snapshot(t.Context()); err != nil || len(s.Nodes) != 2 || len(s.Nodes[1].NodeID) < 8 || !strings.Contains(added, s.Nodes[1].NodeID[:8]) {
		t.Fatalf("missing added node ID: %s, %v", added, err)
	}
	run("sub", "remove", "DE")
	if s, err := client.Snapshot(t.Context()); err != nil || len(s.Nodes) != 1 || s.Nodes[0].Name != "fixture" {
		t.Fatalf("wrong node removed: %+v, %v", s.Nodes, err)
	}
	if output := run("sub", "refresh"); !strings.Contains(output, "No refreshable subscriptions") {
		t.Fatalf("manual subscriptions: %s", output)
	}
	if output := run("status"); !strings.Contains(output, "Disconnected") {
		t.Fatalf("disconnected status: %s", output)
	}
	var refreshFails atomic.Bool
	for _, fixture := range []struct{ name, body, endpoint string }{
		{"ipv6", "socks://[2001:db8::1]:19090#ipv6", "[2001:db8::1]:19090"},
		{"json-ipv6", `{"outbounds":[{"tag":"json-ipv6","type":"socks","server":"[2001:db8::2]","server_port":19091}]}`, "[2001:db8::2]:19091"},
		{"yaml-ipv6", "proxies:\n  - {name: yaml-ipv6, type: socks5, server: '[2001:db8::3]', port: 19092}\n", "[2001:db8::3]:19092"},
		{"control\n\x1b[31mnode\\\"", "socks://127.0.0.1:19090#control%0A%1B%5B31mnode%5C%22", "127.0.0.1:19090"},
	} {
		source := fixture.body
		if !strings.HasPrefix(source, "socks://") {
			feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if refreshFails.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprint(w, fixture.body)
			}))
			defer feed.Close()
			source = feed.URL
		}
		run("sub", "add", source)
		if output := run("sub", "list"); !strings.Contains(output, fixture.endpoint) {
			t.Errorf("imported endpoint missing from subscription list: %s", output)
		}
		if output := run("up", fixture.name, "--proxy"); !strings.Contains(output, fixture.endpoint) || !strings.Contains(output, "Connected via PROXY") {
			t.Errorf("imported endpoint missing from connection details: %s", output)
		}
		escapedName := fmt.Sprintf("%q", fixture.name)
		escapedName = escapedName[1 : len(escapedName)-1]
		run("down")
		if output := run("logs", "daemon"); !strings.Contains(output, fmt.Sprintf("INFO daemon: connected to %s (socks, %s)", escapedName, fixture.endpoint)) ||
			!strings.Contains(output, "INFO daemon: disconnected from "+escapedName) {
			t.Errorf("connection or disconnection missing from log: %s", output)
		}
	}
	refreshFails.Store(true)
	fails("503", "sub", "refresh")
	run("stop")
	srv := httptest.NewTLSServer(nil)
	cert := srv.TLS.Certificates[0]
	srv.Close()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	privateKey, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	must(t, err)
	certPath := filepath.Join(home, "peer.pem")
	must(t, os.WriteFile(certPath, certPEM, 0o600))
	t.Setenv("SSL_CERT_FILE", certPath)
	clientKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	must(t, err)
	serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	must(t, err)
	blocked := make(chan chan struct{}, 1)
	requestStarted := make(chan struct{}, 1)
	var peerPorts, targetPorts [4]int
	var reservations [4]net.PacketConn
	for i, protocol := range []string{"wireguard", "hysteria2", "awg2", "awg3"} {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(25 * time.Millisecond)
			select {
			case release := <-blocked:
				requestStarted <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			default:
			}
			w.Header().Set("X-Justray-Peer", protocol)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer target.Close()
		targetPorts[i] = target.Listener.Addr().(*net.TCPAddr).Port
		packet, err := net.ListenPacket("udp", "0.0.0.0:0")
		must(t, err)
		defer func() { _ = packet.Close() }()
		reservations[i] = packet
		peerPorts[i] = packet.LocalAddr().(*net.UDPAddr).Port
	}
	inboundRegistry := inbound.NewRegistry()
	hysteria2.RegisterInbound(inboundRegistry)
	outboundRegistry := outbound.NewRegistry()
	direct.RegisterOutbound(outboundRegistry)
	endpointRegistry := endpoint.NewRegistry()
	wireguard.RegisterEndpoint(endpointRegistry)
	dnsRegistry := dns.NewTransportRegistry()
	local.RegisterTransport(dnsRegistry)
	peerCtx := sbox.Context(t.Context(), inboundRegistry, outboundRegistry,
		endpointRegistry, dnsRegistry, boxservice.NewRegistry(), certificate.NewRegistry())
	const awg2 = `"jc":4,"jmin":8,"jmax":80,"s1":28,"s2":121,"s3":25,"s4":12,"h1":"1888111000-1888111100","h2":"1888122000-1888122100","h3":"1888133000-1888133100","h4":"1888222333-1888222444","i1":"<b 0xf6>","i2":"<r 8>","i3":"<rc 8>","i4":"<rd 8>","i5":"<t>"`
	const awg3 = `"jc":4,"jmin":10,"jmax":50,"s1":55,"s2":42,"s3":40,"s4":12,"h1":1,"h2":2,"h3":3,"h4":4,"header_protection_key":"pBNbQ3vIFMTZCbCkQtLObNUtsM9hAi+ZhlrgZbH0Xgc=","content_padding_addition":"10-100","rekey_after_time":"100-120","rekey_timeout":"3-7","reject_after_time":"150-180","keepalive_timeout":"5-15","max_handshake_attempts":"15-20","random_trailers":true,"disable_cookies":true`
	peerOptions, err := json.UnmarshalExtendedContext[option.Options](peerCtx, fmt.Appendf(nil, `{
		"outbounds":[{"type":"direct","tag":"direct"}],
		"route":{"rules":[
			{"inbound":"wireguard","action":"route","outbound":"direct","override_address":"127.0.0.1","override_port":%d},
			{"inbound":"hysteria2","action":"route","outbound":"direct","override_address":"127.0.0.1","override_port":%d},
			{"inbound":"awg2","action":"route","outbound":"direct","override_address":"127.0.0.1","override_port":%d},
			{"inbound":"awg3","action":"route","outbound":"direct","override_address":"127.0.0.1","override_port":%d}
		]},
		"endpoints":[{"type":"wireguard","tag":"wireguard","private_key":%q,"listen_port":%d,"workers":1,
			"address":["10.0.0.1/32"],"peers":[{"public_key":%q,"allowed_ips":["10.0.0.2/32"]}]},
			{"type":"wireguard","tag":"awg2","private_key":%q,"listen_port":%d,"workers":1,%s,
			"address":["10.0.0.1/32"],"peers":[{"public_key":%q,"allowed_ips":["10.0.0.2/32"]}]},
			{"type":"wireguard","tag":"awg3","private_key":%q,"listen_port":%d,"workers":1,%s,
			"address":["10.0.0.1/32"],"peers":[{"public_key":%q,"allowed_ips":["10.0.0.2/32"]}]}],
		"inbounds":[{"type":"hysteria2","tag":"hysteria2","listen":"0.0.0.0","listen_port":%d,
			"users":[{"password":"test-password"}],"tls":{"enabled":true,"certificate":%q,"key":%q}}]
	}`, targetPorts[0], targetPorts[1], targetPorts[2], targetPorts[3], base64.StdEncoding.EncodeToString(serverKey.Bytes()), peerPorts[0],
		base64.StdEncoding.EncodeToString(clientKey.PublicKey().Bytes()),
		base64.StdEncoding.EncodeToString(serverKey.Bytes()), peerPorts[2], awg2, base64.StdEncoding.EncodeToString(clientKey.PublicKey().Bytes()),
		base64.StdEncoding.EncodeToString(serverKey.Bytes()), peerPorts[3], awg3, base64.StdEncoding.EncodeToString(clientKey.PublicKey().Bytes()),
		peerPorts[1], certPEM,
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey})))
	must(t, err)
	peer, err := sbox.New(sbox.Options{Options: peerOptions, Context: peerCtx})
	must(t, err)
	defer func() { _ = peer.Close() }()
	for _, packet := range reservations {
		must(t, packet.Close())
	}
	must(t, peer.Start())
	peerAddress := ""
	if iface := peer.Network().InterfaceMonitor().DefaultInterface(); iface != nil {
		for _, address := range iface.Addresses {
			if address.Addr().Is4() {
				peerAddress = address.Addr().String()
				break
			}
		}
	}
	if peerAddress == "" {
		t.Skip("requires an IPv4 address on the default network interface")
	}
	peerNodes := []string{
		fmt.Sprintf(`{"type":"wireguard","tag":"runtime-wg","private_key":%q,"address":["10.0.0.2/32"],"peers":[{"address":%q,"port":%d,"public_key":%q,"allowed_ips":["0.0.0.0/0","::/0"]}]}`,
			base64.StdEncoding.EncodeToString(clientKey.Bytes()), peerAddress, peerPorts[0], base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes())),
		fmt.Sprintf(`{"type":"hysteria2","tag":"runtime-hy2","server":%q,"server_port":%d,"password":"test-password","up_mbps":100,"down_mbps":100,"tls":{"enabled":true,"server_name":"example.com"}}`, peerAddress, peerPorts[1]),
		fmt.Sprintf(`{"type":"wireguard","tag":"runtime-awg2","private_key":%q,"address":["10.0.0.2/32"],"peers":[{"address":%q,"port":%d,"public_key":%q,"allowed_ips":["0.0.0.0/0","::/0"]}],%s}`,
			base64.StdEncoding.EncodeToString(clientKey.Bytes()), peerAddress, peerPorts[2], base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()), awg2),
		fmt.Sprintf(`{"type":"wireguard","tag":"runtime-awg3","private_key":%q,"address":["10.0.0.2/32"],"peers":[{"address":%q,"port":%d,"public_key":%q,"allowed_ips":["0.0.0.0/0","::/0"],"persistent_keepalive_interval":"25-35"}],%s}`,
			base64.StdEncoding.EncodeToString(clientKey.Bytes()), peerAddress, peerPorts[3], base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()), awg3),
	}
	peerNodes = append(peerNodes, strings.Replace(peerNodes[0], "runtime-wg", "duplicate-peer", 1))
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"outbounds":[%s],"endpoints":[%s,%s]}`, peerNodes[1], peerNodes[0], strings.Join(peerNodes[2:], ","))
	}))
	defer feed.Close()
	run("sub", "add", feed.URL)
	for _, content := range []string{
		fmt.Sprintf("proxies:\n  - {name: yaml-awg2, type: wireguard, server: %q, port: %d, private-key: %q, public-key: %q, ip: 10.0.0.2, amnezia-wg-option: {%s}}",
			peerAddress, peerPorts[2], base64.StdEncoding.EncodeToString(clientKey.Bytes()), base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()), awg2),
		fmt.Sprintf("proxies:\n  - {name: yaml-awg3, type: wireguard, server: %q, port: %d, private-key: %q, public-key: %q, ip: 10.0.0.2, persistent-keepalive: '25-35', amnezia-wg-option: {%s}}",
			peerAddress, peerPorts[3], base64.StdEncoding.EncodeToString(clientKey.Bytes()), base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()), strings.ReplaceAll(awg3, "_", "-")),
	} {
		feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, content)
		}))
		defer feed.Close()
		run("sub", "add", feed.URL)
	}
	uriOptions := url.Values{"address": {"10.0.0.2/32"}, "publickey": {base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes())}}
	var awgFields map[string]any
	must(t, json.Unmarshal([]byte("{"+awg2+"}"), &awgFields))
	for name, value := range awgFields {
		uriOptions.Set(name, fmt.Sprint(value))
	}
	run("sub", "add", (&url.URL{Scheme: "wireguard", User: url.User(base64.StdEncoding.EncodeToString(clientKey.Bytes())), Host: fmt.Sprintf("%s:%d", peerAddress, peerPorts[2]), RawQuery: uriOptions.Encode(), Fragment: "uri-awg2"}).String())
	clientConfig := fmt.Sprintf(`{"client_priv_key":%q,"server_pub_key":%q,"client_ip":"10.0.0.2","persistent_keep_alive":"25-35","Jc":"4","Jmin":"10","Jmax":"50","S1":"55","S2":"42","S3":"40","S4":"12","H1":"1","H2":"2","H3":"3","H4":"4","HeaderProtectionKey":"pBNbQ3vIFMTZCbCkQtLObNUtsM9hAi+ZhlrgZbH0Xgc=","ContentPaddingAddition":"10-100","RekeyAfterTime":"100-120","RekeyTimeout":"3-7","RejectAfterTime":"150-180","KeepaliveTimeout":"5-15","MaxHandshakeAttempts":"15-20","RandomTrailers":"on","DisableCookies":"on"}`,
		base64.StdEncoding.EncodeToString(clientKey.Bytes()), base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()))
	for _, compressed := range []bool{false, true} {
		content := fmt.Appendf(nil, `{"format_version":1,"description":"vpn-awg3-%t","hostName":%q,"defaultContainer":"amnezia-awg2","containers":[{"container":"amnezia-awg2","awg":{"port":"%d","last_config":%q}}]}`, compressed, peerAddress, peerPorts[3], clientConfig)
		if compressed {
			encoded := bytes.NewBuffer(binary.BigEndian.AppendUint32(nil, uint32(len(content))))
			compressor := zlib.NewWriter(encoded)
			_, err := compressor.Write(content)
			must(t, err)
			must(t, compressor.Close())
			content = encoded.Bytes()
		}
		run("sub", "add", "vpn://"+base64.RawURLEncoding.EncodeToString(content))
	}
	clientConfig = fmt.Sprintf(`{"hostName":%q,"port":%d,"client_priv_key":%q,"server_pub_key":%q,"client_ip":"10.0.0.2"}`,
		peerAddress, peerPorts[0], base64.StdEncoding.EncodeToString(clientKey.Bytes()), base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()))
	wireguardProfile := fmt.Appendf(nil, `{"description":"vpn-wg","hostName":"ignored.example","port":22,"defaultContainer":"amnezia-wireguard","containers":[{"container":"amnezia-openvpn"},{"container":"amnezia-wireguard","wireguard":{"port":"1","last_config":%q}}]}`, clientConfig)
	run("sub", "add", "vpn://"+base64.RawURLEncoding.EncodeToString(wireguardProfile))
	snapshot, err := client.Snapshot(t.Context())
	must(t, err)
	peerSub := ""
	for _, node := range snapshot.Nodes {
		if node.Name == "runtime-wg" {
			peerSub = node.SubscriptionID
		}
	}
	if peerSub == "" {
		t.Fatal("WG peer missing from subscription")
	}
	prev := snapshot.Settings
	autostart := prev.Autostart == "on"
	trafficClient := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)}), DisableKeepAlives: true,
	}, Timeout: 5 * time.Second}
	defer trafficClient.CloseIdleConnections()
	probeAddress := netip.MustParseAddr("198.18.0.0")
	nextURL := func() string {
		t.Helper()
		next := prev
		probeAddress = probeAddress.Next()
		next.ProbeURL = "http://" + probeAddress.String() + "/"
		must(t, client.SetSettings(t.Context(), prev, next))
		prev = next
		return next.ProbeURL
	}
	traffic := func(protocol string) {
		t.Helper()
		resp, err := trafficClient.Head(nextURL())
		must(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent || resp.Header.Get("X-Justray-Peer") != protocol {
			t.Fatalf("traffic: %s, peer=%q, expected=%q", resp.Status, resp.Header.Get("X-Justray-Peer"), protocol)
		}
	}
	probe := func(name string) {
		t.Helper()
		nextURL()
		run("probe", name)
		snapshot, err := client.Snapshot(t.Context())
		must(t, err)
		for _, result := range snapshot.Nodes {
			if result.SubscriptionID == peerSub && (name == peerSub || result.Name == name) && (!result.Probed || result.Probing || !result.Alive) {
				t.Fatalf("missing successful probe result: %+v", result)
			}
		}
	}
	run("down")
	probe(peerSub)
	for _, node := range []struct{ name, protocol, peer string }{
		{"runtime-hy2", "hysteria2", "hysteria2"}, {"runtime-wg", "wireguard", "wireguard"},
		{"vpn-wg", "wireguard", "wireguard"},
		{"runtime-awg2", "amneziawg", "awg2"}, {"yaml-awg2", "amneziawg", "awg2"}, {"uri-awg2", "amneziawg", "awg2"},
		{"runtime-awg3", "amneziawg", "awg3"}, {"yaml-awg3", "amneziawg", "awg3"}, {"vpn-awg3-false", "amneziawg", "awg3"}, {"vpn-awg3-true", "amneziawg", "awg3"},
	} {
		if output := run("up", node.name, "--proxy"); !strings.Contains(output, node.protocol) {
			t.Fatalf("connection protocol %s missing: %s", node.protocol, output)
		}
		traffic(node.peer)
		probe(node.name)
		probe(peerSub)
		if node.protocol == "wireguard" {
			probe("duplicate-peer")
		}
		traffic(node.peer)
	}
	uriOptions.Set("jmin", "81")
	run("sub", "add", (&url.URL{Scheme: "wireguard", User: url.User(base64.StdEncoding.EncodeToString(clientKey.Bytes())), Host: fmt.Sprintf("%s:%d", peerAddress, peerPorts[2]), RawQuery: uriOptions.Encode(), Fragment: "invalid-awg"}).String())
	failureCtx, cancelFailure := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancelFailure()
	if output, err := exec.CommandContext(failureCtx, filepath.Join(bin, "justray"), "up", "invalid-awg", "--proxy").CombinedOutput(); err == nil {
		t.Fatalf("invalid AWG junk range: %s, %v", output, err)
	}
	traffic("awg3")
	run("stop")
	start()
	ready(autostart)
	run("up", "--proxy")
	traffic("awg3")
	for _, transition := range []struct{ probe, target, protocol string }{
		{"runtime-wg", "runtime-hy2", "hysteria2"},
		{"duplicate-peer", "runtime-wg", "wireguard"},
	} {
		nextURL()
		release := make(chan struct{})
		blocked <- release
		probeResult := make(chan error, 1)
		probeCtx, cancelProbe := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancelProbe()
		go func() {
			output, err := exec.CommandContext(probeCtx, filepath.Join(bin, "justray"), "probe", transition.probe).CombinedOutput()
			if len(output) != 0 {
				err = fmt.Errorf("unexpected probe output: %s (%v)", output, err)
			}
			probeResult <- err
		}()
		select {
		case <-requestStarted:
		case <-probeCtx.Done():
			t.Fatal("WG probe did not reach the server")
		}
		run("up", transition.target, "--proxy")
		close(release)
		if err := <-probeResult; err != nil {
			t.Fatalf("probe after switching nodes: %v", err)
		}
		traffic(transition.protocol)
	}
	run("up", "fixture", "--proxy")
	run("stop")
	start()
	ready(autostart)
	run("down")
	run("stop")
	start()
	ready(false)
	run("stop")

	disk := store.Disk{Dir: dir}
	state, err := disk.Load()
	must(t, err)
	state.Pending = &store.Pending{Ref: state.Last}
	must(t, disk.SaveState(state))
	listener, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	must(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	start()
	ready(false)
	if output, err := exec.Command(filepath.Join(bin, "justray"), "status").CombinedOutput(); err == nil {
		t.Fatalf("restore failure reported success: %s", output)
	}
	_ = listener.Close()
	run("stop")

	broken := store.Subscription{
		ID: "default", Name: "Default",
		Nodes: []domain.Node{{Name: "Paris"}, {ID: "abcd1234", Name: "Oslo"}},
	}
	must(t, disk.SaveState(store.State{Subscriptions: []store.Subscription{broken}}))
	prevState, err := os.ReadFile(ipc.State(dir))
	must(t, err)
	fails("missing ID", "sub", "remove", "Paris")
	fails("missing ID", "probe", "Paris")
	fails("missing ID", "up", "--proxy", "Paris")
	run("stop")
	if nextState, err := os.ReadFile(ipc.State(dir)); err != nil || !bytes.Equal(prevState, nextState) {
		t.Fatalf("state changed after missing ID: %s, %v", nextState, err)
	}

	if runtime.GOOS != "linux" || !elevate.Needed(syscall.EPERM) {
		return
	}
	state.Pending = &store.Pending{Ref: state.Last, Tun: true}
	must(t, disk.SaveState(state))
	auth := filepath.Join(home, "auth")
	t.Setenv("TEST_AUTH", auth)
	must(t, os.WriteFile(filepath.Join(bin, "pkexec"), []byte("#!/bin/sh\necho request >> \"$TEST_AUTH\"\nwhile [ ! -f \"$TEST_AUTH.release\" ]; do sleep 0.02; done\nexit 1\n"), 0o700))
	t.Cleanup(func() { _ = os.WriteFile(auth+".release", nil, 0o600) })
	start()
	deadline := time.Now().Add(10 * time.Second)
	for _, err := os.Stat(auth); err != nil; _, err = os.Stat(auth) {
		if time.Now().After(deadline) {
			t.Fatal("daemon did not request elevation")
		}
		time.Sleep(20 * time.Millisecond)
	}
	statusCtx, cancelStatus := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancelStatus()
	statusResult := make(chan error, 1)
	go func() {
		_, err := exec.CommandContext(statusCtx, filepath.Join(bin, "justray"), "status").CombinedOutput()
		statusResult <- err
	}()
	duplicate := start()
	select {
	case <-duplicate:
		t.Fatal("duplicate exited before elevation completed")
	case <-time.After(700 * time.Millisecond):
	}
	select {
	case result := <-statusResult:
		t.Fatalf("client did not wait for authorization: %v", result)
	default:
	}
	must(t, os.WriteFile(auth+".release", nil, 0o600))
	if result := <-statusResult; result == nil {
		t.Fatal("waiting client unexpectedly succeeded without elevation")
	}
	ready(false)
	select {
	case <-duplicate:
	case <-time.After(10 * time.Second):
		t.Fatal("duplicate did not exit")
	}
	run("up", "--proxy")
	data, err := os.ReadFile(auth)
	if err != nil || string(data) != "request\n" {
		t.Fatalf("elevation requests: %q, %v", data, err)
	}
	for attempt := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		output, err := exec.CommandContext(ctx, filepath.Join(bin, "justray"), "up", "--tun").CombinedOutput()
		cancel()
		if err == nil {
			t.Fatalf("runtime elevation failure unexpectedly succeeded: %s", output)
		}
		ready(true)
		data, err = os.ReadFile(auth)
		if err != nil || string(data) != strings.Repeat("request\n", attempt+2) {
			t.Fatalf("repeated elevation: %q, %v", data, err)
		}
	}
	run("stop")
	start()
	ready(autostart)
	run("status")
	run("stop")
}
