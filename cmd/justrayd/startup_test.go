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
	"reflect"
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
	database := func(edit func(*store.State)) store.State {
		t.Helper()
		db, err := store.Open(dir)
		must(t, err)
		defer func() { must(t, db.Close()) }()
		state, err := db.Load()
		must(t, err)
		if edit != nil {
			edit(&state)
			must(t, db.SaveSubscriptions(state.Session, state.Subscriptions...))
		}
		return state
	}
	config := filepath.Join(dir, "settings.json")
	client := ipc.New(ipc.Socket(dir))
	invoke := func(args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "justray"), args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		return string(stdout), stderr.String(), err
	}
	run := func(args ...string) string {
		t.Helper()
		output, stderr, err := invoke(args...)
		verify(t, err == nil, "%v: %s%s, %v", args, output, stderr, err)
		return output
	}
	fails := func(code int, args ...string) {
		t.Helper()
		output, stderr, err := invoke(args...)
		exit, ok := err.(*exec.ExitError)
		verify(t, ok && exit.ExitCode() == code, "%v: expected exit code %d, got %s%s, %v", args, code, output, stderr, err)
	}
	t.Cleanup(func() { _ = client.Shutdown(context.Background()) })
	start := func(args ...string) <-chan struct{} {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "justrayd"), args...)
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
		verify(t, snapshot.Status.Connected == connected, "connection: %+v", snapshot.Status)
	}
	must(t, os.Remove(filepath.Dir(ipc.Socket(dir))))
	run("down")
	_, err = os.Stat(filepath.Join(dir, "justray.db"))
	verify(t, os.IsNotExist(err), "down created a database: %v", err)
	fails(1, "up", "--regex")
	fails(1, "probe", "-r", "[")
	_, err = os.Stat(filepath.Dir(ipc.Socket(dir)))
	verify(t, os.IsNotExist(err), "unexpected IPC directory: %v", err)
	fails(2, "stop")
	must(t, os.WriteFile(config, []byte(`{"connection":{"proxy_port":-1}}`), 0o600))
	fails(1, "up")
	verify(t, client.Ping(t.Context()) != nil, "daemon started with an invalid config")
	must(t, os.WriteFile(config, fmt.Appendf(nil, `{"general":{"log_level":"info"},"connection":{"proxy_port":%d}}`, port), 0o600))
	run("sub", "add", "socks://127.0.0.1:19090#fixture")
	added := run("sub", "add", "socks://127.0.0.1:19091#DE")
	s, err := client.Snapshot(t.Context())
	verify(t, err == nil && len(s.Nodes) == 2 && len(s.Nodes[1].NodeID) >= 8 && strings.Contains(added, s.Nodes[1].NodeID[:8]), "missing added node ID: %s, %v", added, err)
	run("sub", "remove", "DE")
	s, err = client.Snapshot(t.Context())
	verify(t, err == nil && len(s.Nodes) == 1 && s.Nodes[0].Name == "fixture", "wrong node removed: %+v, %v", s.Nodes, err)
	run("sub", "refresh")
	var refreshFails atomic.Bool
	checkFixture := func(name, body, endpoint string) {
		t.Helper()
		source := body
		if !strings.HasPrefix(source, "socks://") {
			feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if refreshFails.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			t.Cleanup(feed.Close)
			source = feed.URL
		}
		run("sub", "add", source)
		if output := run("up", name, "--proxy"); !strings.Contains(output, endpoint) {
			t.Errorf("imported endpoint missing from connection details: %s", output)
		}
		run("down")
	}
	checkFixture("ipv6", "socks://[2001:db8::1]:19090#ipv6", "[2001:db8::1]:19090")
	checkFixture("json-ipv6", `{"outbounds":[{"tag":"json-ipv6","type":"socks","server":"[2001:db8::2]","server_port":19091}]}`, "[2001:db8::2]:19091")
	checkFixture("yaml-ipv6", "proxies:\n  - {name: yaml-ipv6, type: socks5, server: '[2001:db8::3]', port: 19092}\n", "[2001:db8::3]:19092")
	checkFixture("control\n\x1b[31mnode\\\"", "socks://127.0.0.1:19090#control%0A%1B%5B31mnode%5C%22", "127.0.0.1:19090")
	log := run("logs", "daemon")
	verify(t, strings.Contains(log, `control\n\x1b[31mnode`) && !strings.Contains(log, "control\n"), "control characters in the node name were not escaped")
	refreshFails.Store(true)
	fails(1, "sub", "refresh")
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
	newTarget := func(protocol string) int {
		t.Helper()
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
		t.Cleanup(target.Close)
		return target.Listener.Addr().(*net.TCPAddr).Port
	}
	reserveUDP := func() (net.PacketConn, int) {
		t.Helper()
		packet, err := net.ListenPacket("udp", "0.0.0.0:0")
		must(t, err)
		t.Cleanup(func() { _ = packet.Close() })
		return packet, packet.LocalAddr().(*net.UDPAddr).Port
	}
	wgTargetPort := newTarget("wireguard")
	wgPacket, wgPeerPort := reserveUDP()
	hy2TargetPort := newTarget("hysteria2")
	hy2Packet, hy2PeerPort := reserveUDP()
	awg2TargetPort := newTarget("awg2")
	awg2Packet, awg2PeerPort := reserveUDP()
	awg3TargetPort := newTarget("awg3")
	awg3Packet, awg3PeerPort := reserveUDP()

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
	clientPrivate := base64.StdEncoding.EncodeToString(clientKey.Bytes())
	clientPublic := base64.StdEncoding.EncodeToString(clientKey.PublicKey().Bytes())
	serverPrivate := base64.StdEncoding.EncodeToString(serverKey.Bytes())
	serverPublic := base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes())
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
	}`, wgTargetPort, hy2TargetPort, awg2TargetPort, awg3TargetPort,
		serverPrivate, wgPeerPort, clientPublic,
		serverPrivate, awg2PeerPort, awg2, clientPublic,
		serverPrivate, awg3PeerPort, awg3, clientPublic,
		hy2PeerPort, certPEM,
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey})))
	must(t, err)
	peer, err := sbox.New(sbox.Options{Options: peerOptions, Context: peerCtx})
	must(t, err)
	defer func() { _ = peer.Close() }()
	must(t, wgPacket.Close())
	must(t, hy2Packet.Close())
	must(t, awg2Packet.Close())
	must(t, awg3Packet.Close())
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

	wgNode := fmt.Sprintf(`{"type":"wireguard","tag":"runtime-wg","private_key":%q,"address":["10.0.0.2/32"],"peers":[{"address":%q,"port":%d,"public_key":%q,"allowed_ips":["0.0.0.0/0","::/0"]}]}`,
		clientPrivate, peerAddress, wgPeerPort, serverPublic)
	hy2Node := fmt.Sprintf(`{"type":"hysteria2","tag":"runtime-hy2","server":%q,"server_port":%d,"password":"test-password","up_mbps":100,"down_mbps":100,"tls":{"enabled":true,"server_name":"example.com"}}`, peerAddress, hy2PeerPort)
	awg2Node := fmt.Sprintf(`{"type":"wireguard","tag":"runtime-awg2","private_key":%q,"address":["10.0.0.2/32"],"peers":[{"address":%q,"port":%d,"public_key":%q,"allowed_ips":["0.0.0.0/0","::/0"]}],%s}`,
		clientPrivate, peerAddress, awg2PeerPort, serverPublic, awg2)
	awg3Node := fmt.Sprintf(`{"type":"wireguard","tag":"runtime-awg3","private_key":%q,"address":["10.0.0.2/32"],"peers":[{"address":%q,"port":%d,"public_key":%q,"allowed_ips":["0.0.0.0/0","::/0"],"persistent_keepalive_interval":"25-35"}],%s}`,
		clientPrivate, peerAddress, awg3PeerPort, serverPublic, awg3)
	duplicatePeer := strings.Replace(wgNode, "runtime-wg", "duplicate-peer", 1)
	peerFeed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"outbounds":[%s],"endpoints":[%s,%s,%s,%s]}`, hy2Node, wgNode, awg2Node, awg3Node, duplicatePeer)
	}))
	defer peerFeed.Close()
	run("sub", "add", peerFeed.URL)
	addFeed := func(body string) {
		t.Helper()
		feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, body)
		}))
		t.Cleanup(feed.Close)
		run("sub", "add", feed.URL)
	}
	addFeed(fmt.Sprintf("proxies:\n  - {name: yaml-awg2, type: wireguard, server: %q, port: %d, private-key: %q, public-key: %q, ip: 10.0.0.2, amnezia-wg-option: {%s}}",
		peerAddress, awg2PeerPort, clientPrivate, serverPublic, awg2))
	addFeed(fmt.Sprintf("proxies:\n  - {name: yaml-awg3, type: wireguard, server: %q, port: %d, private-key: %q, public-key: %q, ip: 10.0.0.2, persistent-keepalive: '25-35', amnezia-wg-option: {%s}}",
		peerAddress, awg3PeerPort, clientPrivate, serverPublic, strings.ReplaceAll(awg3, "_", "-")))
	uriOptions := url.Values{
		"address": {"10.0.0.2/32"}, "publickey": {serverPublic}, "jc": {"4"}, "jmin": {"8"}, "jmax": {"80"},
		"s1": {"28"}, "s2": {"121"}, "s3": {"25"}, "s4": {"12"}, "h1": {"1888111000-1888111100"},
		"h2": {"1888122000-1888122100"}, "h3": {"1888133000-1888133100"}, "h4": {"1888222333-1888222444"},
		"i1": {"<b 0xf6>"}, "i2": {"<r 8>"}, "i3": {"<rc 8>"}, "i4": {"<rd 8>"}, "i5": {"<t>"},
	}
	run("sub", "add", (&url.URL{Scheme: "wireguard", User: url.User(clientPrivate), Host: fmt.Sprintf("%s:%d", peerAddress, awg2PeerPort), RawQuery: uriOptions.Encode(), Fragment: "uri-awg2"}).String())
	addVPN := func(content []byte) {
		t.Helper()
		run("sub", "add", "vpn://"+base64.RawURLEncoding.EncodeToString(content))
	}
	awg3Config := fmt.Sprintf(`{"client_priv_key":%q,"server_pub_key":%q,"client_ip":"10.0.0.2","persistent_keep_alive":"25-35","Jc":"4","Jmin":"10","Jmax":"50","S1":"55","S2":"42","S3":"40","S4":"12","H1":"1","H2":"2","H3":"3","H4":"4","HeaderProtectionKey":"pBNbQ3vIFMTZCbCkQtLObNUtsM9hAi+ZhlrgZbH0Xgc=","ContentPaddingAddition":"10-100","RekeyAfterTime":"100-120","RekeyTimeout":"3-7","RejectAfterTime":"150-180","KeepaliveTimeout":"5-15","MaxHandshakeAttempts":"15-20","RandomTrailers":"on","DisableCookies":"on"}`,
		clientPrivate, serverPublic)
	addVPN(fmt.Appendf(nil, `{"format_version":1,"description":"vpn-awg3-false","hostName":%q,"defaultContainer":"amnezia-awg2","containers":[{"container":"amnezia-awg2","awg":{"port":"%d","last_config":%q}}]}`, peerAddress, awg3PeerPort, awg3Config))
	compressedProfile := fmt.Appendf(nil, `{"format_version":1,"description":"vpn-awg3-true","hostName":%q,"defaultContainer":"amnezia-awg2","containers":[{"container":"amnezia-awg2","awg":{"port":"%d","last_config":%q}}]}`, peerAddress, awg3PeerPort, awg3Config)
	encoded := bytes.NewBuffer(binary.BigEndian.AppendUint32(nil, uint32(len(compressedProfile))))
	compressor := zlib.NewWriter(encoded)
	_, err = compressor.Write(compressedProfile)
	must(t, err)
	must(t, compressor.Close())
	addVPN(encoded.Bytes())
	wgConfig := fmt.Sprintf(`{"hostName":%q,"port":%d,"client_priv_key":%q,"server_pub_key":%q,"client_ip":"10.0.0.2"}`,
		peerAddress, wgPeerPort, clientPrivate, serverPublic)
	addVPN(fmt.Appendf(nil, `{"description":"vpn-wg","hostName":"ignored.example","port":22,"defaultContainer":"amnezia-wireguard","containers":[{"container":"amnezia-openvpn"},{"container":"amnezia-wireguard","wireguard":{"port":"1","last_config":%q}}]}`, wgConfig))

	snapshot, err := client.Snapshot(t.Context())
	must(t, err)
	peerSub := ""
	for _, node := range snapshot.Nodes {
		if node.Name == "runtime-wg" {
			peerSub = node.SubscriptionID
		}
	}
	verify(t, peerSub != "", "WG peer missing from subscription")
	prev := snapshot.Settings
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
		verify(t, resp.StatusCode == http.StatusNoContent && resp.Header.Get("X-Justray-Peer") == protocol, "traffic: %s, peer=%q, expected=%q", resp.Status, resp.Header.Get("X-Justray-Peer"), protocol)
	}
	probe := func(name string) {
		t.Helper()
		nextURL()
		run("probe", name)
		snapshot, err := client.Snapshot(t.Context())
		must(t, err)
		found := false
		for _, result := range snapshot.Nodes {
			if result.SubscriptionID != name && result.Name != name {
				continue
			}
			found = true
			verify(t, result.Probed && !result.Probing && result.Alive, "missing successful probe result: %+v", result)
		}
		verify(t, found, "probe target %q disappeared", name)
	}
	probe(peerSub)
	checkNode := func(name, peer string) {
		t.Helper()
		run("up", name, "--proxy")
		probe(name)
		if name == "runtime-wg" {
			probe(peerSub)
			probe("duplicate-peer")
		}
		traffic(peer)
	}
	checkNode("runtime-hy2", "hysteria2")
	checkNode("runtime-wg", "wireguard")
	checkNode("vpn-wg", "wireguard")
	checkNode("runtime-awg2", "awg2")
	checkNode("yaml-awg2", "awg2")
	checkNode("uri-awg2", "awg2")
	checkNode("runtime-awg3", "awg3")
	checkNode("yaml-awg3", "awg3")
	checkNode("vpn-awg3-false", "awg3")
	checkNode("vpn-awg3-true", "awg3")
	uriOptions.Set("jmin", "81")
	run("sub", "add", (&url.URL{Scheme: "wireguard", User: url.User(clientPrivate), Host: fmt.Sprintf("%s:%d", peerAddress, awg2PeerPort), RawQuery: uriOptions.Encode(), Fragment: "invalid-awg"}).String())
	fails(1, "up", "invalid-awg", "--proxy")
	traffic("awg3")
	run("stop")
	start()
	ready(true)
	traffic("awg3")

	switchDuringProbe := func(probeName, target, protocol string) {
		t.Helper()
		nextURL()
		release := make(chan struct{})
		blocked <- release
		probeResult := make(chan error, 1)
		probeCtx, cancelProbe := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancelProbe()
		go func() {
			probeResult <- exec.CommandContext(probeCtx, filepath.Join(bin, "justray"), "probe", probeName).Run()
		}()
		select {
		case <-requestStarted:
		case <-probeCtx.Done():
			t.Fatal("WG probe did not reach the server")
		}
		run("up", target, "--proxy")
		close(release)
		err := <-probeResult
		verify(t, err == nil, "probe after switching nodes: %v", err)
		traffic(protocol)
	}
	switchDuringProbe("runtime-wg", "runtime-hy2", "hysteria2")
	switchDuringProbe("duplicate-peer", "runtime-wg", "wireguard")
	run("stop")
	run("up", "-r", "^fixture$", "--proxy")
	log = run("logs", "daemon")
	verify(t, strings.Count(log, "connected to ") == 1, "unexpected connection on startup: %s", log)
	run("stop")
	start()
	ready(true)
	run("down")
	run("stop")
	start()
	ready(false)
	run("up")
	// daemon started between the IPC check and --down
	out, err := exec.CommandContext(t.Context(), filepath.Join(bin, "justrayd"), "--down").CombinedOutput()
	verify(t, err == nil, "concurrent startup: %s, %v", out, err)
	ready(false)
	run("up")
	run("stop")
	run("down")
	start()
	ready(false)
	run("stop")

	database(func(state *store.State) {
		state.Connected = true
	})
	listener, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	must(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	added, warning, err := invoke("sub", "add", "socks://127.0.0.1:19092#offline")
	verify(t, err == nil && strings.Contains(added, "Node ID") && !strings.Contains(added, "Warning:"), "sub add: %s%s, %v", added, warning, err)
	verify(t, strings.Contains(warning, "Warning:"), "missing restore warning on stderr: %s", warning)
	ready(false)
	fails(1, "status")
	run("sub", "remove", "offline")
	_ = listener.Close()
	run("down")
	run("stop")

	state := database(nil)
	database(func(s *store.State) {
		s.Subscriptions[0].Nodes = []domain.Node{{Name: "Paris"}, {ID: "abcd1234", Name: "Oslo"}}
	})
	prevState := database(nil)
	fails(1, "sub", "remove", "Paris")
	fails(1, "probe", "Paris")
	fails(1, "up", "--proxy", "Paris")
	run("stop")
	verify(t, reflect.DeepEqual(prevState, database(nil)), "state changed after missing ID")

	if runtime.GOOS != "linux" || !elevate.Needed(syscall.EPERM) {
		return
	}
	database(func(s *store.State) {
		*s = state
	})
	auth := filepath.Join(home, "auth")
	t.Setenv("TEST_AUTH", auth)
	must(t, os.WriteFile(filepath.Join(bin, "pkexec"), []byte("#!/bin/sh\necho request >> \"$TEST_AUTH\"\nwhile [ ! -f \"$TEST_AUTH.release\" ]; do sleep 0.02; done\nexit 1\n"), 0o700))
	t.Cleanup(func() { _ = os.WriteFile(auth+".release", nil, 0o600) })
	start("--tun", state.Selected.SubscriptionID, state.Selected.NodeID)
	deadline := time.Now().Add(10 * time.Second)
	for _, err := os.Stat(auth); err != nil; _, err = os.Stat(auth) {
		if time.Now().After(deadline) {
			t.Fatal("daemon did not request elevation")
		}
		time.Sleep(20 * time.Millisecond)
	}
	statusResult := make(chan error, 1)
	go func() {
		_, _, err := invoke("status")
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
	verify(t, (<-statusResult) != nil, "waiting client unexpectedly succeeded without elevation")
	ready(false)
	select {
	case <-duplicate:
	case <-time.After(10 * time.Second):
		t.Fatal("duplicate did not exit")
	}
	run("stop")
	database(func(s *store.State) { s.Connected, s.Mode = true, store.Tun })
	run("up", "--proxy")
	data, err := os.ReadFile(auth)
	verify(t, err == nil && string(data) == "request\n", "up --proxy requested TUN permissions: %q, %v", data, err)
	fails(1, "up", "--tun")
	ready(true)
	for _, cmd := range []string{"up", "status"} {
		stdout, stderr, err := invoke(cmd)
		verify(t, err == nil && !strings.Contains(stdout+stderr, "Warning:"), "%s after failed switch: %s%s, %v", cmd, stdout, stderr, err)
	}
	data, err = os.ReadFile(auth)
	verify(t, err == nil && string(data) == strings.Repeat("request\n", 2), "repeated elevation: %q, %v", data, err)
	fails(1, "up", "--tun")
	ready(true)
	data, err = os.ReadFile(auth)
	verify(t, err == nil && string(data) == strings.Repeat("request\n", 3), "repeated elevation: %q, %v", data, err)
	run("stop")
	start()
	ready(true)
	run("status")
	run("stop")
	saved := database(nil)
	verify(t, saved.Connected && saved.Mode == store.Proxy && saved.Selected == state.Selected, "saved proxy connection: %+v", saved.Session)
}
