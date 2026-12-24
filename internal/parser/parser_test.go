package parser

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sagernet/sing-box/option"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

func TestParseURI(t *testing.T) {
	vmess := base64.StdEncoding.EncodeToString([]byte(`{"ps":"node","add":"example.com","port":"443","id":"11111111-1111-1111-1111-111111111111","net":"ws","path":"/ray","tls":"tls","sni":"example.com"}`))
	cases := map[string]struct {
		uri      string
		protocol domain.Proto
		server   string
		port     int
	}{
		"vless":       {"vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls&sni=example.com#node", domain.VLESS, "example.com", 443},
		"trojan":      {"trojan://secret@example.com:443#node", domain.Trojan, "example.com", 443},
		"shadowsocks": {"ss://YWVzLTI1Ni1nY206cGFzcw==@example.com:8388#node", domain.SS, "example.com", 8388},
		"ss stls":     {"ss://YWVzLTI1Ni1nY206cGFzcw@example.com:8388/?plugin=shadow-tls;version=0;password=p", domain.SS, "example.com", 8388},
		"hysteria":    {"hysteria://example.com:443?auth=secret&upmbps=50&downmbps=200&obfs=none&obfsParam=ignored#node", domain.HY1, "example.com", 443},
		"hysteria2":   {"hysteria2://user:pass@example.com:443?obfs=none&obfs-password=ignored#node", domain.HY2, "example.com", 443},
		"hy2 alias":   {"hy2://user:pass@example.com:443#node", domain.HY2, "example.com", 443},
		"tuic":        {"tuic://11111111-1111-1111-1111-111111111111:pass@example.com:443#node", domain.TUIC, "example.com", 443},
		"tuic5":       {"tuic5://11111111-1111-1111-1111-111111111111:pass@example.com:443#node", domain.TUIC, "example.com", 443},
		"tuicv5":      {"tuicv5://11111111-1111-1111-1111-111111111111:pass@example.com:443#node", domain.TUIC, "example.com", 443},
		"anytls":      {"anytls://secret@example.com:443#node", domain.AnyTLS, "example.com", 443},
		"socks5":      {"socks5://user:pass@example.com:1080#node", domain.SOCKS, "example.com", 1080},
		"socks alias": {"socks://user:pass@example.com:1080#node", domain.SOCKS, "example.com", 1080},
		"wireguard":   {"wireguard://priv%2Fkey@example.com:51820?publickey=pub%2Bkey&address=10.0.0.2%2F32#node", domain.WG, "example.com", 51820},
		"wg alias":    {"wg://priv@example.com:51820?publickey=pub&address=10.0.0.2%2F32&keepalive=20-65535#node", domain.WG, "example.com", 51820},
		"shadowtls":   {"shadowtls://:secret@example.com:443?version=0&sni=cloud.example#node", domain.Shadow, "example.com", 443},
		"stls alias":  {"shadow-tls://secret@example.com:443#node", domain.Shadow, "example.com", 443},
		"stls":        {"stls://secret@example.com:443#node", domain.Shadow, "example.com", 443},
		"http":        {"http://user:pass@example.com:80#node", domain.HTTP, "example.com", 80},
		"https":       {"https://user:pass@example.com:443#node", domain.HTTP, "example.com", 443},
		"vmess":       {"vmess://" + vmess + "#node", domain.VMess, "example.com", 443},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if !IsLink(testCase.uri) {
				t.Fatalf("IsLink(%.20q) = false", testCase.uri)
			}
			node, err := ParseURI(testCase.uri)
			if err != nil {
				t.Fatalf("ParseURI: %v", err)
			}
			if node.Protocol != testCase.protocol || node.Server != testCase.server || node.Port != testCase.port {
				t.Fatalf("got %s %s:%d, want %s %s:%d", node.Protocol, node.Server, node.Port, testCase.protocol, testCase.server, testCase.port)
			}
			switch {
			case testCase.protocol == domain.WG && len(node.WireGuard) == 0:
				t.Fatal("missing WireGuard settings")
			case testCase.protocol == domain.Shadow && (node.ShadowTLS == nil || node.ShadowTLS.Version != 3):
				t.Fatalf("expected ShadowTLS v3, got %+v", node.ShadowTLS)
			case name == "ss stls" && (node.ShadowTLS == nil || node.ShadowTLS.Version != 3):
				t.Fatalf("expected default ShadowTLS v3, got %+v", node.ShadowTLS)
			case node.Obfs != "" || node.ObfsPassword != "":
				t.Fatal("unexpected obfuscation")
			}
		})
	}
}

func TestParseURIRejects(t *testing.T) {
	invalidURIs := []string{
		"",
		"not a uri at all",
		"http://example.com",
		"vless://example.com:443",           // no uuid
		"trojan://example.com",              // no host:port
		"ss://not-base64-and-no-at@x:1",     // undecodable
		"vmess://not-base64-json",           // undecodable
		"hysteria2://user:pass@example.com", // missing port
		"hysteria://example.com:443?upmbps=50&downmbps=100",
		"vless://%ff@example.com:443",
		"wireguard://priv@example.com:51820?publickey=pub&address=10.0.0.2/32&mtu=%zz",
		"wg://priv@example.com:51820?publickey=pub&address=10.0.0.2/32&keepalive=65536",
		"wg://priv@example.com:51820?publickey=pub&address=10.0.0.2/32&keepalive=20-65536",
		"ss://YWVzLTI1Ni1nY206cGFzcw@example.com:8388/?plugin=shadow-tls;version=4;password=p",
		"vless://11111111-1111-1111-1111-111111111111@example.com:443?security=invalid",
		"vmess://" + base64.StdEncoding.EncodeToString([]byte(`{"add":"example.com","port":443,"id":"11111111-1111-1111-1111-111111111111","tls":{}}`)),
	}
	for _, uri := range invalidURIs {
		if _, err := ParseURI(uri); err == nil {
			t.Errorf("ParseURI(%.40q): want error, got none", uri)
		}
	}
}

func TestParseSubscriptionList(t *testing.T) {
	body := "trojan://secret@example.com:443#one\nvless://11111111-1111-1111-1111-111111111111@example.org:8443?security=tls#two"
	for name, data := range map[string]string{
		"plain":      "# a comment line\n\n" + body + "\nhttps://youtu.be/dQw4w9WgXcQ",
		"base64":     base64.StdEncoding.EncodeToString([]byte(body)),
		"BOM plain":  "\ufeff" + body,
		"BOM base64": "\ufeff" + base64.StdEncoding.EncodeToString([]byte(body)),
	} {
		t.Run(name, func(t *testing.T) {
			nodes, _, err := ParseSubscription([]byte(data))
			if err != nil || len(nodes) != 2 {
				t.Fatalf("got %d nodes, err %v", len(nodes), err)
			}
		})
	}
}

func TestParseSubscriptionXray(t *testing.T) {
	nodes, _, err := ParseSubscription([]byte(`[{
		"remarks": "Germany VLESS",
		"outbounds": [
			{"tag": "proxy", "protocol": "vless",
			 "settings": {"vnext": [{"address": "1.2.3.4", "port": 443, "users": [{"id": "uuid", "flow": "xtls-rprx-vision"}]}]},
			 "streamSettings": {"security": "reality", "realitySettings": {"publicKey": "pubkey", "shortId": "shortid"}}},
			{"protocol": "vmess", "settings": {"vnext": [{"address": "1.2.3.4", "port": 443, "users": [{"id": "uuid", "security": "AES-128-GCM"}]}]},
			 "streamSettings": {"network": "tcp", "method": "ws", "wsSettings": {"headers": {"host": "cdn.example"}}}},
			{"tag": "direct", "protocol": "freedom"}
		]
	}]`))
	if err != nil || len(nodes) != 2 || nodes[1].Protocol != domain.VMess {
		t.Fatalf("ParseSubscription Xray: err=%v, nodes=%+v", err, nodes)
	}
	node := nodes[0]
	if node.Name != "Germany VLESS" || node.Protocol != domain.VLESS || node.Server != "1.2.3.4" || node.Port != 443 {
		t.Fatalf("unexpected node: %+v", node)
	}
	if node.Reality == nil || node.Reality.PublicKey != "pubkey" || node.Reality.ShortID != "shortid" {
		t.Fatalf("unexpected reality: %+v", node.Reality)
	}
	if node.Auth.Flow != "xtls-rprx-vision" {
		t.Fatalf("unexpected flow: %q", node.Auth.Flow)
	}
	if node := nodes[1]; node.Auth.Method != "aes-128-gcm" || node.Transport.Host != "cdn.example" {
		t.Fatalf("unexpected vmess: %+v", node)
	}
}

func TestParseClashProtocols(t *testing.T) {
	yaml := `proxies:
  - name: vl
    type: vless
    server: 1.1.1.1
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    reality-opts:
      public-key: pub
      short-id: "1234"
  - name: vm
    type: vmess
    server: 1.1.1.1
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    cipher: auto
    tls: true
    network: ws
    ws-opts: {v2ray-http-upgrade: true, path: "/ws?ed=2048&token=abc", headers: {host: cdn.example}}
  - name: ss
    type: ss
    server: 1.1.1.1
    port: 8388
    cipher: aes-128-gcm
    password: pass
    plugin: shadow-tls
    plugin-opts:
      host: cloud.example
      password: sec
      version: 3
  - name: hy2
    type: hysteria2
    server: 1.1.1.1
    port: 443
    password: pass
    obfs: salamander
    obfs-password: obfs
  - name: hy1
    type: hysteria
    server: 1.1.1.1
    port: 443
    auth-str: pass
    up: 100Mbps
    down: "200 Mbps"
    obfs: none
  - name: tc
    type: tuic
    server: 1.1.1.1
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    password: pass
  - name: at
    type: anytls
    server: 1.1.1.1
    port: 443
    password: pass
  - name: hp
    type: http
    server: 1.1.1.1
    port: 8080
    username: u
    password: p
`
	nodes, _, err := ParseSubscription([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseSubscription Clash: %v", err)
	}
	if len(nodes) != 8 {
		t.Fatalf("got %d nodes, want 8", len(nodes))
	}
	if nodes[0].Protocol != domain.VLESS || nodes[0].Reality == nil || nodes[0].Reality.PublicKey != "pub" {
		t.Fatalf("unexpected vless: %+v", nodes[0])
	}
	if nodes[1].Protocol != domain.VMess || nodes[1].TLS == nil {
		t.Fatalf("unexpected vmess: %+v", nodes[1])
	}
	if tr := nodes[1].Transport; tr.Network != "httpupgrade" || tr.Host != "cdn.example" || tr.Path != "/ws?token=abc" {
		t.Fatalf("unexpected HTTP upgrade: %+v", tr)
	}
	if nodes[2].Protocol != domain.SS || nodes[2].ShadowTLS == nil || nodes[2].ShadowTLS.SNI != "cloud.example" {
		t.Fatalf("unexpected ss: %+v", nodes[2])
	}
	if nodes[3].Protocol != domain.HY2 || nodes[3].Obfs != "salamander" {
		t.Fatalf("unexpected hy2: %+v", nodes[3])
	}
	if nodes[4].Protocol != domain.HY1 || nodes[4].UpMbps != 100 || nodes[4].DownMbps != 200 || nodes[4].ObfsPassword != "" {
		t.Fatalf("unexpected hy1: %+v", nodes[4])
	}
	if nodes[5].Protocol != domain.TUIC || nodes[5].Auth.UUID == "" {
		t.Fatalf("unexpected tuic: %+v", nodes[5])
	}
	if nodes[6].Protocol != domain.AnyTLS {
		t.Fatalf("unexpected anytls: %+v", nodes[6])
	}
	if nodes[7].Protocol != domain.HTTP || nodes[7].Auth.Username != "u" {
		t.Fatalf("unexpected http: %+v", nodes[7])
	}
}

func TestIsLinkHTTP(t *testing.T) {
	for _, link := range []string{
		"http://user:pass@example.com:8080#node",
		"https://user:pass@example.com:8443#node",
		"http://example.com:8080#node",
		"https://example.com:8443#node",
	} {
		if !IsLink(link) {
			t.Errorf("IsLink(%q) = false, want true", link)
		}
	}
	for _, subscriptionURL := range []string{
		"https://example.com/sub/token",
		"https://example.com:8443/sub?token=abc#MySub",
		"https://example.com",
	} {
		if IsLink(subscriptionURL) {
			t.Errorf("IsLink(%q) = true, want false", subscriptionURL)
		}
	}
}

func TestParseSingBox(t *testing.T) {
	raw := `{"outbounds":[
		{"type":"selector","tag":"select","outbounds":["vless-out"]},
		{"type":"vless","tag":"vl","server":"example.com","server_port":443,"uuid":"uuid",
		 "tls":{"enabled":true,"reality":{"enabled":true,"public_key":"pub","short_id":"1234"}},
		 "transport":{"type":"ws","path":"/ws"}},
		{"type":"shadowtls","tag":"stls","server":"example.com","server_port":443,"password":"p","version":3,"tls":{"enabled":true}},
		{"type":"shadowsocks","method":"aes-128-gcm","password":"p","detour":"stls"},
		{"type":"hysteria2","tag":"hy2","server":"example.com","server_port":443,"password":"p",
		 "tls":{"enabled":true},"obfs":{"type":"salamander","password":"obfs"}},
		{"type":"hysteria","server":"example.com","server_port":443,"auth":"AP8=","tls":{"enabled":true}},
		{"type":"shadowtls","tag":"standalone","server":"example.com","server_port":443,"password":"p","version":3,"tls":{"enabled":true}}
	],"endpoints":[
		{"type":"WireGuard","tag":"wg","private_key":"priv","address":["10.0.0.2/32"],
		 "peers":[{"address":"example.com","port":51820,"public_key":"pub","reserved":[1,2,3]},
		          {"address":"other.example","port":51821,"public_key":"other"}]}
	]}`
	nodes, _, err := ParseSubscription([]byte(raw))
	if err != nil || len(nodes) != 6 {
		t.Fatalf("unexpected nodes len %d, err=%v", len(nodes), err)
	}
	vless, err := outbound.New(nodes[0], "vless")
	if err != nil || vless.Outbounds[0].Options.(*option.VLESSOutboundOptions).TLS.Reality.PublicKey != "pub" || nodes[0].Transport.Network != "ws" {
		t.Fatalf("unexpected vless: %+v", nodes[0])
	}
	ss, err := outbound.New(nodes[1], "ss")
	shadowsocks := ss.Outbounds
	if err != nil || nodes[1].Name != "example.com" || len(shadowsocks) != 2 ||
		shadowsocks[0].Options.(*option.ShadowTLSOutboundOptions).Version != 3 || shadowsocks[1].Options.(*option.ShadowsocksOutboundOptions).Detour != shadowsocks[0].Tag {
		t.Fatalf("unexpected ss+stls: %+v", nodes[1])
	}
	mismatched := nodes[1]
	mismatched.Native = []json.RawMessage{nodes[1].Native[0], nodes[4].Native[0]}
	if _, err := outbound.New(mismatched, "ss"); err == nil {
		t.Fatal("accepted a ShadowTLS companion with the wrong tag")
	}
	hysteria, err := outbound.New(nodes[2], "hy2")
	if err != nil || hysteria.Outbounds[0].Options.(*option.Hysteria2OutboundOptions).Obfs.Password != "obfs" {
		t.Fatalf("unexpected hy2: %+v", nodes[2])
	}
	solo, err := outbound.New(nodes[4], "solo")
	standalone := solo.Outbounds
	if err != nil || len(standalone) != 1 || standalone[0].Tag != "solo" || standalone[0].Type != "shadowtls" {
		t.Fatalf("standalone ShadowTLS: %+v, %v", standalone, err)
	}
	var wg outbound.WireGuard
	if nodes[5].Protocol != domain.WG || json.Unmarshal(nodes[5].WireGuard, &wg) != nil || wg.PeerPublicKey != "pub" || !slices.Equal(wg.Reserved, []byte{1, 2, 3}) {
		t.Fatalf("unexpected wg: %+v", nodes[5])
	}
	config, err := outbound.New(nodes[5], "wg")
	if err != nil {
		t.Fatal(err)
	}
	if peers := config.Endpoint.Options.(*option.WireGuardEndpointOptions).Peers; len(peers) != 2 || peers[1].PublicKey != "other" {
		t.Fatalf("unexpected WireGuard peers: %+v", peers)
	}
}

func FuzzParseSubscription(f *testing.F) {
	f.Add([]byte("trojan://secret@example.com:443#one\nvless://11111111-1111-1111-1111-111111111111@example.org:8443?security=tls#two"))
	f.Add([]byte(base64.StdEncoding.EncodeToString([]byte("ss://YWVzLTI1Ni1nY206cGFzcw==@example.com:8388#one"))))
	f.Add([]byte("proxies:\n  - {name: x, type: trojan, server: example.com, port: 443, password: secret}"))
	f.Add([]byte(`[{"remarks":"test","outbounds":[{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":"1.1.1.1","port":443,"users":[{"id":"uuid"}]}]}}]}]`))
	f.Add([]byte(`{"outbounds":[{"type":"vless","server":"1.1.1.1","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111"}]}`))
	f.Add([]byte(""))
	f.Add([]byte("\x00\x01\xff not utf8 \xfe"))

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = ParseSubscription(data)
	})
}

func TestXrayNames(t *testing.T) {
	nodes, _, err := ParseSubscription([]byte(`{
		"remarks": "Switzerland",
		"outbounds": [
			{"tag": "proxy-decoy-1-direct", "protocol": "vless", "settings": {"vnext": [{"address": "one.example", "port": 443, "users": [{"id": "one"}]}]}},
			{"tag": "proxy-wl-1-direct", "protocol": "vless",
			 "settings": {"vnext": [{"address": "two.example", "port": 443, "users": [{"id": "two"}]}]},
			 "streamSettings": {"network": "grpc", "grpcSettings": {"serviceName": "proxy"}}}
		]
	}`))
	if err != nil {
		t.Fatalf("ParseSubscription Xray: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2", len(nodes))
	}
	if nodes[0].Name != "Switzerland (proxy-decoy-1-direct)" {
		t.Errorf("unexpected name %q", nodes[0].Name)
	}
	if nodes[1].Name != "Switzerland (proxy-wl-1-direct)" {
		t.Errorf("unexpected name %q", nodes[1].Name)
	}
	if nodes[1].Transport.Network != "grpc" || nodes[1].Transport.ServiceName != "proxy" {
		t.Errorf("unexpected transport: %+v", nodes[1].Transport)
	}
}

func TestXrayEndpoints(t *testing.T) {
	nodes, _, err := ParseSubscription([]byte(`{
		"outbounds": [{"protocol": "vless", "settings": {"vnext": [
			{"address": "one.example", "port": 443, "users": [{"id": "one"}, {"id": "two"}]},
			{"address": "two.example", "port": 8443, "users": [{"id": "three"}]}
		]}}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 || nodes[2].Server != "two.example" || nodes[2].Auth.UUID != "three" {
		t.Fatalf("unexpected nodes: %+v", nodes)
	}
}

func TestXrayInvalid(t *testing.T) {
	for _, body := range []string{
		`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"port":443,"users":[{"id":"uuid"}]}]}}]}`,
		`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443,"users":[{"id":"uuid"}]}]},"streamSettings":{"network":"invalid"}}]}`,
		`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443,"users":[{"id":"11111111-1111-1111-1111-111111111111"}]}]},"streamSettings":{"security":"invalid"}}]}`,
	} {
		if _, _, err := ParseSubscription([]byte(body)); err == nil {
			t.Fatalf("accepted invalid xray config: %s", body)
		}
	}
}

func TestParseXHTTPExtra(t *testing.T) {
	raw := `{"mode":"packet-up","path":"/uploadfiles/","xPaddingKey":"_dc","xPaddingHeader":"X-Cache","xPaddingMethod":"tokenish","uplinkHTTPMethod":"GET","xPaddingObfsMode":true,"xPaddingPlacement":"queryInHeader"}`
	n, err := ParseURI(xhttpURI(raw))
	if err != nil {
		t.Fatalf("ParseURI: %v", err)
	}
	if n.Transport.Network != "xhttp" {
		t.Fatalf("unexpected network: %s", n.Transport.Network)
	}
	if n.Transport.Extra != raw {
		t.Fatalf("unexpected Extra: got %q, want %q", n.Transport.Extra, raw)
	}
}

func TestParseH2Transport(t *testing.T) {
	check := func(name string, nodes []domain.Node, err error) {
		t.Helper()
		if err != nil || len(nodes) != 1 {
			t.Fatalf("%s: err=%v nodes=%+v", name, err, nodes)
		}
		if tr := nodes[0].Transport; tr.Network != "http" || tr.Host != "h2.example" || tr.Path != "/h2" {
			t.Fatalf("%s: unexpected transport: %+v", name, tr)
		}
	}
	for _, query := range []string{"type=h2", "net=h2", "network=h2"} {
		n, err := ParseURI("vless://11111111-1111-1111-1111-111111111111@example.com:443?" + query + "&host=h2.example&path=/h2")
		check(query, []domain.Node{n}, err)
	}
	const yaml = "proxies: [{name: h2, type: vmess, server: 1.1.1.1, port: 443, uuid: 11111111-1111-1111-1111-111111111111, cipher: auto, network: h2, h2-opts: {host: [h2.example], path: /h2}}]"
	nodes, _, err := ParseSubscription([]byte(yaml))
	check("clash", nodes, err)
}

func TestParseVMessXHTTPExtra(t *testing.T) {
	raw := `{"mode":"packet-up","uplinkHTTPMethod":"GET"}`
	vm := `{"add":"example.com","port":"443","id":"11111111-1111-1111-1111-111111111111","net":"xhttp","extra":"` + strings.ReplaceAll(raw, `"`, `\"`) + `"}`
	n, err := ParseURI("vmess://" + base64.StdEncoding.EncodeToString([]byte(vm)))
	if err != nil {
		t.Fatalf("ParseURI vmess: %v", err)
	}
	if n.Transport.Network != "xhttp" || n.Transport.Extra != raw {
		t.Fatalf("unexpected transport: %+v", n.Transport)
	}
}

func xhttpURI(extra string) string {
	return "vless://11111111-1111-1111-1111-111111111111@example.com:443?type=xhttp&extra=" + url.QueryEscape(extra)
}

func TestWireGuardReserved(t *testing.T) {
	const uri = "wg://private@example.com:51820?publickey=public&address=10.0.0.2/32&reserved="
	for encoded, want := range map[string][]byte{"1,2,3": {1, 2, 3}, "+wAA": {251, 0, 0}} {
		n, err := ParseURI(uri + encoded)
		var wg outbound.WireGuard
		if err != nil || json.Unmarshal(n.WireGuard, &wg) != nil || !slices.Equal(wg.Reserved, want) {
			t.Fatalf("reserved %q: err=%v, got %v, want %v", encoded, err, wg.Reserved, want)
		}
	}
	n, err := ParseURI("wireguard://example.com:51820?private_key=priv&public_key=pub&preshared_key=psk&address=10.0.0.2/32&i1=<b+0xf6>&header_protection_key=abc+def;ghi=")
	var wg outbound.WireGuard
	if err != nil || json.Unmarshal(n.WireGuard, &wg) != nil || wg.PeerPublicKey != "pub" || wg.PreSharedKey != "psk" {
		t.Fatalf("unexpected wg keys: err=%v, wg=%+v", err, n.WireGuard)
	}
	if wg.I1 != "<b 0xf6>" || wg.HeaderProtectionKey != "abc+def;ghi=" {
		t.Fatalf("unexpected AWG fields: %+v", wg)
	}
}

func TestImplicitReality(t *testing.T) {
	n, err := ParseURI("vless://11111111-1111-1111-1111-111111111111@example.com:443?publicKey=publickey&shortId=1234&sni=example.com&packet-encoding=packetaddr&service_name=svc&type=grpc")
	if err != nil || n.Reality == nil || n.Reality.PublicKey != "publickey" || n.Reality.ShortID != "1234" || n.PacketEncoding != "packetaddr" || n.TLS.Insecure || n.Transport.ServiceName != "svc" {
		t.Fatalf("unexpected implicit reality: err=%v, node=%+v", err, n)
	}
}

func TestParseHysteriaAuth(t *testing.T) {
	for _, uri := range []string{
		"hysteria://example.com:443?auth=secret_token&upmbps=50&downmbps=200",
		"hysteria://example.com:443?auth_str=secret_token&upmbps=50&downmbps=200",
		"hysteria://secret_token@example.com:443?upmbps=50&downmbps=200",
		"hysteria://:secret_token@example.com:443",
	} {
		n, err := ParseURI(uri)
		if err != nil {
			t.Fatalf("ParseURI(%q): %v", uri, err)
		}
		if n.Auth.Password != "secret_token" {
			t.Errorf("ParseURI(%q): got auth %q, want %q", uri, n.Auth.Password, "secret_token")
		}
	}
}

func TestParseClashFingerprints(t *testing.T) {
	yaml := "proxies:\n" +
		"  - {name: cert, type: trojan, server: example.com, port: 443, password: p, fingerprint: " + strings.Repeat("a", 64) + "}\n" +
		"  - {name: utls, type: trojan, server: example.com, port: 443, password: p, client-fingerprint: firefox, fingerprint: " + strings.Repeat("a", 64) + "}\n" +
		"  - {name: stls, type: shadow-tls, server: example.com, port: 443, password: p, server_name: cloud.example}\n" +
		"  - {name: wg, type: wg, server: example.com, port: 51820, private-key: priv, public-key: pub, address: 10.0.0.2/32, reserved: '1,2,3'}\n"
	nodes, warning, err := ParseSubscription([]byte(yaml))
	if err != nil || len(nodes) != 2 || nodes[0].Protocol != domain.Shadow || nodes[1].Protocol != domain.WG || warning == "" {
		t.Fatalf("unexpected nodes: %v, err=%v", nodes, err)
	}
	var wg outbound.WireGuard
	if err := json.Unmarshal(nodes[1].WireGuard, &wg); err != nil || !slices.Equal(wg.Reserved, []byte{1, 2, 3}) {
		t.Fatalf("unexpected reserved bytes: %v, err=%v", wg.Reserved, err)
	}
}

func TestSubscriptionGarbage(t *testing.T) {
	if _, _, err := ParseSubscription([]byte("nothing here parses as anything\nnor does this")); err == nil {
		t.Fatal("want error, got none")
	}
}

func TestUpgradePath(t *testing.T) {
	if got := upgradePath("/my%20ws?foo=bar&ed=2048"); got != "/my%20ws?foo=bar" {
		t.Fatalf("upgradePath = %q, want %q", got, "/my%20ws?foo=bar")
	}
}
