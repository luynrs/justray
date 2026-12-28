package parser

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sagernet/sing-box/option"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestParseURI(t *testing.T) {
	vmess := base64.StdEncoding.EncodeToString([]byte(`{"ps":"node","add":"example.com","port":"443","id":"11111111-1111-1111-1111-111111111111","net":"ws","path":"/ray","tls":"tls","sni":"example.com"}`))
	check := func(uri string, protocol domain.Proto, server string, port int, shadowTLS bool) {
		t.Helper()
		node, err := ParseURI(uri)
		must(t, err)
		if node.Protocol != protocol || node.Server != server || node.Port != port {
			t.Fatalf("got %s %s:%d, want %s %s:%d", node.Protocol, node.Server, node.Port, protocol, server, port)
		}
		if _, err := outbound.New(node, "proxy"); err != nil {
			t.Fatalf("unusable share link: %v", err)
		}
		if (shadowTLS && (node.ShadowTLS == nil || node.ShadowTLS.Version != 3)) || node.Obfs != "" || node.ObfsPassword != "" {
			t.Fatalf("unexpected ShadowTLS or obfuscation: %+v, %q, %q", node.ShadowTLS, node.Obfs, node.ObfsPassword)
		}
	}
	check("vless://11111111-1111-1111-1111-111111111111@example.com:443?security=tls&sni=example.com#node", domain.VLESS, "example.com", 443, false)
	check("trojan://secret@example.com:443#node", domain.Trojan, "example.com", 443, false)
	check("ss://YWVzLTI1Ni1nY206cGFzcw==@example.com:8388#node", domain.SS, "example.com", 8388, false)
	check("ss://YWVzLTI1Ni1nY206cGFzcw@example.com:8388/?plugin=shadow-tls;version=0;password=p", domain.SS, "example.com", 8388, true)
	check("hysteria://example.com:443?auth=secret&upmbps=50&downmbps=200&obfs=none&obfsParam=ignored#node", domain.HY1, "example.com", 443, false)
	check("hysteria2://user:pass@example.com:443?obfs=none&obfs-password=ignored#node", domain.HY2, "example.com", 443, false)
	check("hy2://user:pass@example.com:443#node", domain.HY2, "example.com", 443, false)
	check("tuic://11111111-1111-1111-1111-111111111111:pass@example.com:443#node", domain.TUIC, "example.com", 443, false)
	check("tuic5://11111111-1111-1111-1111-111111111111:pass@example.com:443#node", domain.TUIC, "example.com", 443, false)
	check("tuicv5://11111111-1111-1111-1111-111111111111:pass@example.com:443#node", domain.TUIC, "example.com", 443, false)
	check("anytls://secret@example.com:443#node", domain.AnyTLS, "example.com", 443, false)
	check("socks5://user:pass@example.com:1080#node", domain.SOCKS, "example.com", 1080, false)
	check("socks://user:pass@example.com:1080#node", domain.SOCKS, "example.com", 1080, false)
	check("wireguard://priv%2Fkey@example.com:51820?publickey=pub%2Bkey&address=10.0.0.2%2F32#node", domain.WG, "example.com", 51820, false)
	check("wg://priv@example.com:51820?publickey=pub&address=10.0.0.2%2F32&keepalive=20-65535#node", domain.WG, "example.com", 51820, false)
	check("shadowtls://:secret@example.com:443?version=0&sni=cloud.example#node", domain.Shadow, "example.com", 443, true)
	check("shadow-tls://secret@example.com:443#node", domain.Shadow, "example.com", 443, true)
	check("stls://secret@example.com:443#node", domain.Shadow, "example.com", 443, true)
	check("http://user:pass@example.com", domain.HTTP, "example.com", 80, false)
	check("https://user:pass@example.com", domain.HTTP, "example.com", 443, false)
	check("https://example.com:8443#node", domain.HTTP, "example.com", 8443, false)
	check("vmess://"+vmess+"#node", domain.VMess, "example.com", 443, false)
}

func TestParseURIRejects(t *testing.T) {
	const wg = "wg://priv@example.com:51820?publickey=pub&address=10.0.0.2/32&"
	reject := func(uri string) {
		t.Helper()
		if _, err := ParseURI(uri); err == nil {
			t.Fatalf("accepted invalid URI %q", uri)
		}
	}
	reject("not a uri at all")
	reject("vless://example.com:443") // no uuid
	reject("trojan://example.com")    // no host:port
	reject("trojan://secret@example.com:bad")
	reject("ss://not-base64-and-no-at@x:1")     // undecodable
	reject("vmess://not-base64-json")           // undecodable
	reject("hysteria2://user:pass@example.com") // missing port
	reject("hysteria://example.com:443?upmbps=50&downmbps=100")
	reject("hysteria://secret@example.com:443?upmbps=invalid")
	reject("hysteria://secret@example.com:443?downmbps=invalid")
	reject("hysteria://secret@example.com:443?upmbps=-1")
	reject("shadowtls://secret@example.com:443?version=invalid")
	reject("vless://%ff@example.com:443")
	reject(wg + "mtu=%zz")
	reject(wg + "keepalive=-1")
	reject(wg + "keepalive=65536")
	reject(wg + "keepalive=20-65536")
	reject(wg + "I1=%3Cb%200xff%3E%0Areplace_peers=true")
	reject(wg + "h1=100&awg_h1=200")
	reject(wg + "J1=%3Cb%200xff%3E")
	reject(wg + "awg_unknown=1")
	reject("vpn://!")
	reject("vpn://" + base64.RawURLEncoding.EncodeToString([]byte("0000invalid-zlib")))
	reject("ss://YWVzLTI1Ni1nY206cGFzcw@example.com:8388/?plugin=shadow-tls;version=4;password=p")
	reject("vless://11111111-1111-1111-1111-111111111111@example.com:443?security=invalid")
	reject("vmess://" + base64.StdEncoding.EncodeToString([]byte(`{"add":"example.com","port":443,"id":"11111111-1111-1111-1111-111111111111","tls":{}}`)))

	checkFeed := func(feed string) {
		t.Helper()
		if _, err := ParseURI(feed); err != ErrNotLink {
			t.Fatalf("subscription URL %q: %v", feed, err)
		}
	}
	checkFeed("https://example.com")
	checkFeed("https://example.com/sub/token")
	checkFeed("https://example.com:8443/sub?token=abc#MySub")
}

func TestAmneziaRejects(t *testing.T) {
	const client = `{"client_priv_key":"secret","server_pub_key":"peer","client_ip":"10.0.0.2"}`
	container := fmt.Sprintf(`{"container":"amnezia-awg2","awg":{"port":"51820","last_config":%q}}`, client)
	reject := func(name, profile string) {
		t.Helper()
		buf := bytes.NewBuffer(binary.BigEndian.AppendUint32(nil, uint32(len(profile))))
		w := zlib.NewWriter(buf)
		_, err := w.Write([]byte(profile))
		must(t, err)
		must(t, w.Close())
		if _, err := ParseURI("vpn://" + base64.RawURLEncoding.EncodeToString(buf.Bytes())); err == nil {
			t.Fatalf("accepted invalid Amnezia profile: %s", name)
		}
	}
	reject("malformed", `{"containers":[`)
	reject("future version", `{"format_version":2,"hostName":"example.com","containers":[`+container+`]}`)
	reject("admin export", `{"defaultContainer":"amnezia-awg2","containers":[{"container":"amnezia-awg2","awg":{}}]}`)
	reject("wrong default", `{"hostName":"example.com","defaultContainer":"amnezia-openvpn","containers":[`+container+`]}`)
	reject("ambiguous", `{"hostName":"example.com","containers":[`+container+`,`+container+`]}`)
	reject("missing keys", `{"hostName":"example.com","containers":[{"container":"amnezia-awg2","awg":{"port":51820,"last_config":"{}"}}]}`)
	reject("SSH port", fmt.Sprintf(`{"hostName":"example.com","port":22,"containers":[{"container":"amnezia-awg2","awg":{"last_config":%q}}]}`, client))
	reject("size limit", `{"hostName":"example.com","containers":[`+container+`],"description":"`+strings.Repeat("x", 1<<20)+`"}`)
}

func TestLegacyShadowsocks(t *testing.T) {
	check := func(content, password, name string) {
		t.Helper()
		n, err := ParseURI("ss://" + base64.StdEncoding.EncodeToString([]byte(content)))
		if err != nil || n.Server != "example.com" || n.Port != 8388 || n.Auth.Password != password || n.Name != name {
			t.Fatalf("legacy Shadowsocks %q: %+v, %v", content, n, err)
		}
	}
	check("aes-256-gcm:pa#ss@example.com:8388", "pa#ss", "example.com")
	check("aes-256-gcm:pa?ss@example.com:8388", "pa?ss", "example.com")
	check("aes-256-gcm:pa@ss#word?more%2F@example.com:8388#user@work", "pa@ss#word?more%2F", "user@work")
	check("aes-256-gcm:pass@example.com:8388?unused=user@work#embedded", "pass", "embedded")
	check("aes-256-gcm:p@example.com:8388#remark@new.example:443", "p", "remark@new.example:443")
}

func TestShadowTLSHostname(t *testing.T) {
	check := func(query, want string) {
		t.Helper()
		n, err := ParseURI("shadowtls://secret@proxy.example:443?" + query)
		if err != nil || n.TLS == nil || n.ShadowTLS == nil || n.TLS.SNI != want || n.ShadowTLS.SNI != want {
			t.Fatalf("hostname for %q: TLS=%+v ShadowTLS=%+v, %v", query, n.TLS, n.ShadowTLS, err)
		}
	}
	check("", "proxy.example")
	check("host=cover.example", "cover.example")
	check("sni=tls.example&host=cover.example", "tls.example")
	check("peer=tls.example&host=cover.example", "tls.example")
	check("server_name=tls.example", "tls.example")
	check("serverName=tls.example", "tls.example")
}

func TestParseSubscriptionList(t *testing.T) {
	body := "trojan://secret@example.com:443#one\nvless://11111111-1111-1111-1111-111111111111@example.org:8443?security=tls#two"
	check := func(data string) {
		t.Helper()
		nodes, warning, err := ParseSubscription([]byte(data))
		if err != nil || warning != "" || len(nodes) != 2 || nodes[0].Name != "one" || nodes[1].Name != "two" {
			t.Fatalf("list %q: nodes=%+v warning=%q err=%v", data, nodes, warning, err)
		}
	}
	check("\ufeff# a comment line\n\n" + body + "\nhttps://example.com")
	check(base64.StdEncoding.EncodeToString([]byte("\ufeff" + body)))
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
	if node.Name != "Germany VLESS" || node.Protocol != domain.VLESS || node.Server != "1.2.3.4" || node.Port != 443 || node.Auth.Flow != "xtls-rprx-vision" {
		t.Fatalf("unexpected node: %+v", node)
	}
	if node.Reality == nil || node.Reality.PublicKey != "pubkey" || node.Reality.ShortID != "shortid" {
		t.Fatalf("unexpected reality: %+v", node.Reality)
	}
	if node := nodes[1]; node.Auth.Method != "aes-128-gcm" || node.Transport.Host != "cdn.example" {
		t.Fatalf("unexpected vmess: %+v", node)
	}
}

func TestParseClashProtocols(t *testing.T) {
	yaml := `proxies:
  - {type: vless, server: 1.1.1.1, port: 443, uuid: uuid, reality-opts: {public-key: pub, short-id: "1234"}}
  - {type: vmess, server: 1.1.1.1, port: 443, uuid: uuid, cipher: auto, tls: true, network: ws,
     ws-opts: {v2ray-http-upgrade: true, path: "/my%20ws?ed=2048&token=abc", headers: {host: cdn.example}}}
  - {type: ss, server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: pass,
     plugin: shadow-tls, plugin-opts: {host: cloud.example, password: sec, version: 3}}
  - {type: hysteria2, server: 1.1.1.1, port: 443, password: pass, obfs: salamander, obfs-password: obfs, up: "50 Mbps", down: 200}
  - {type: hysteria, server: 1.1.1.1, port: 443, auth-str: pass, up: 100Mbps, down: "200 Mbps", obfs: none}
  - {type: tuic, server: 1.1.1.1, port: 443, uuid: uuid, password: pass}
  - {type: anytls, server: 1.1.1.1, port: 443, password: pass}
  - {type: http, server: 1.1.1.1, port: 8080, username: u, password: p}
`
	nodes, warning, err := ParseSubscription([]byte(yaml))
	if err != nil || len(nodes) != 8 || warning != "" {
		t.Fatalf("got %d nodes, warning %q, err %v", len(nodes), warning, err)
	}
	if nodes[0].Protocol != domain.VLESS || nodes[0].Reality == nil || nodes[0].Reality.PublicKey != "pub" {
		t.Fatalf("unexpected vless: %+v", nodes[0])
	}
	if nodes[1].Protocol != domain.VMess || nodes[1].TLS == nil {
		t.Fatalf("unexpected vmess: %+v", nodes[1])
	}
	if tr := nodes[1].Transport; tr.Network != "httpupgrade" || tr.Host != "cdn.example" || tr.Path != "/my%20ws?token=abc" {
		t.Fatalf("unexpected HTTP upgrade: %+v", tr)
	}
	if nodes[2].Protocol != domain.SS || nodes[2].ShadowTLS == nil || nodes[2].ShadowTLS.SNI != "cloud.example" {
		t.Fatalf("unexpected ss: %+v", nodes[2])
	}
	if nodes[3].Protocol != domain.HY2 || nodes[3].Obfs != "salamander" || nodes[3].UpMbps != 50 || nodes[3].DownMbps != 200 {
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

func TestParseSingBox(t *testing.T) {
	const maxMbps = math.MaxInt / 125000
	raw := fmt.Sprintf(`{"outbounds":[
		{"type":"vless","tag":"vl","server":"example.com","server_port":443,"uuid":"uuid",
		 "tls":{"enabled":true,"reality":{"enabled":true,"public_key":"pub","short_id":"1234"}},
		 "transport":{"type":"ws","path":"/ws"}},
		{"type":"shadowtls","tag":"stls","server":"example.com","server_port":443,"password":"p","version":3,"tls":{"enabled":true}},
		{"type":"selector","tag":"select","outbounds":["vl"]},
		{"type":"shadowsocks","method":"aes-128-gcm","password":"p","detour":"stls"},
		{"type":"hysteria2","tag":"hy2","server":"example.com","server_port":443,"password":"p","up_mbps":%d,"down_mbps":0,
		 "tls":{"enabled":true},"obfs":{"type":"salamander","password":"obfs"}},
		{"type":"hysteria","server":"example.com","server_port":443,"auth":"AP8=","tls":{"enabled":true}},
		{"type":"shadowtls","tag":"standalone","server":"example.com","server_port":443,"password":"p","version":3,"tls":{"enabled":true}}
	],"endpoints":[
		{"type":"WireGuard","tag":"wg","private_key":"priv","address":["10.0.0.2/32"],
		 "peers":[{"address":"example.com","port":51820,"public_key":"pub","reserved":[1,2,3]},
		          {"address":"other.example","port":51821,"public_key":"other"}]}
	]}`, maxMbps)
	nodes, warning, err := ParseSubscription([]byte(raw))
	if err != nil || len(nodes) != 6 || warning != "" {
		t.Fatalf("got %d nodes, warning %q, err %v", len(nodes), warning, err)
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
	if err != nil || nodes[2].UpMbps != maxMbps || nodes[2].DownMbps != 0 || hysteria.Outbounds[0].Options.(*option.Hysteria2OutboundOptions).Obfs.Password != "obfs" {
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
	f.Add([]byte("trojan://secret@example.com:443#one\nbroken://two"))
	f.Add([]byte(base64.StdEncoding.EncodeToString([]byte("socks://example.com:1080"))))
	f.Add([]byte("proxies: [{type: trojan, server: example.com, port: 443, password: secret}]"))
	f.Add([]byte(`[{"protocol":"trojan","settings":{"servers":[{"address":"example.com","port":443,"password":"p"}]}}]`))
	f.Add([]byte(`{"outbounds":[{"type":"vless","server":"1.1.1.1","server_port":443,"uuid":"uuid"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		nodes, _, err := ParseSubscription(data)
		if err == nil && len(nodes) == 0 {
			t.Fatal("accepted a subscription without usable nodes")
		}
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
	if err != nil || len(nodes) != 2 || nodes[0].Name != "Switzerland (proxy-decoy-1-direct)" || nodes[1].Name != "Switzerland (proxy-wl-1-direct)" {
		t.Fatalf("Xray names: %+v, %v", nodes, err)
	}
	if nodes[1].Transport.Network != "grpc" || nodes[1].Transport.ServiceName != "proxy" {
		t.Errorf("unexpected transport: %+v", nodes[1].Transport)
	}
}

func TestXrayEndpoints(t *testing.T) {
	nodes, _, err := ParseSubscription([]byte(`[{
		"remarks": "first",
		"outbounds": [{"protocol": "vless", "settings": {"vnext": [
			{"address": "one.example", "port": 443, "users": [{"id": "one"}, {"id": "two"}]},
			{"address": "two.example", "port": 8443, "users": [{"id": "three"}]}
		]}}]
	},{
		"remarks": "second",
		"outbounds": [{"protocol": "trojan", "settings": {"servers": [
			{"address": "three.example", "port": 443, "password": "a"},
			{"address": "four.example", "port": 8443, "password": "b"}
		]}}]
	}]`))
	if err != nil || len(nodes) != 5 || nodes[0].Auth.UUID != "one" || nodes[1].Auth.UUID != "two" ||
		nodes[2].Name != "first" || nodes[2].Server != "two.example" || nodes[2].Auth.UUID != "three" ||
		nodes[3].Name != "second" || nodes[3].Auth.Password != "a" || nodes[4].Server != "four.example" || nodes[4].Auth.Password != "b" {
		t.Fatalf("unexpected endpoints: %+v, %v", nodes, err)
	}
}

func TestSubscriptionRejects(t *testing.T) {
	const xhttp = `{"type":"vless","server":"example.com","server_port":443,"uuid":"uuid","transport":{"type":"xhttp",`
	const hy2 = `{"type":"hysteria2","server":"example.com","server_port":443,"password":"secret","tls":{"enabled":true},`
	const clashHY2 = `proxies: [{type: hysteria2, server: example.com, port: 443, password: secret, `
	const clashWG = `proxies: [{type: wireguard, server: example.com, port: 51820, private-key: secret, public-key: peer, ip: 10.0.0.2, `
	const wg = `{"type":"wireguard","private_key":"secret","address":["10.0.0.2/32"],"peers":[{"address":"example.com","port":51820,"public_key":"peer"}],`
	reject := func(body string) {
		t.Helper()
		if _, _, err := ParseSubscription([]byte(body)); err == nil {
			t.Fatalf("accepted invalid subscription: %s", body)
		}
	}
	reject("nothing here parses as anything")
	reject(`{"outbounds":[]}`)
	reject(`{"outbounds":[{"type":"direct"},{"type":"selector","outbounds":["direct"]}]}`)
	reject(`{"outbounds":[{"protocol":"freedom"},{"protocol":"blackhole"}]}`)
	reject(`{"outbounds":[{"type":"vless","server":"example.com"`)
	reject("proxies:\n  - {name: bad, type: trojan, server: example.com, port: [}")
	reject(`{"type":"shadowsocks","server":"example.com","server_port":443,"method":"aes-128-gcm","password":"secret","transport":{"type":"ws"}}`)
	reject(`{"type":"vless","server":"example.com","server_port":443}`)
	reject(`{"type":"trojan","server":"example.com","server_port":443}`)
	reject(`{"type":"shadowtls","server":"example.com","server_port":443,"password":"secret","version":3}`)
	reject(`[{"type":"shadowtls","tag":"stls","server":"example.com","server_port":443,"password":"secret","version":3,"tls":{"enabled":false}},{"type":"shadowsocks","method":"aes-128-gcm","password":"secret","detour":"stls"}]`)
	reject(`[{"type":"shadowtls","tag":"stls","server":"example.com","server_port":443,"password":"secret","version":3,"tls":{"enabled":true},"detour":"missing"},{"type":"shadowsocks","method":"aes-128-gcm","password":"secret","detour":"stls"}]`)
	reject(`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"port":443,"users":[{"id":"uuid"}]}]}}]}`)
	reject(`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443,"users":[{"id":"uuid"}]}]},"streamSettings":{"network":"invalid"}}]}`)
	reject(`{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443,"users":[{"id":"uuid"}]}]},"streamSettings":{"security":"invalid"}}`)
	reject(`{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443,"users":[{"id":"uuid"}]}],"servers":[{"address":"other","port":443,"password":"secret"}]}}`)
	reject(`{"protocol":"trojan","settings":{"servers":[{"address":"example.com","port":443,"password":"secret"}]},"streamSettings":{"network":"xhttp","xhttpSettings":{"extra":{"downloadSettings":{"address":"other"}}}}}`)
	reject(`proxies: [{type: trojan, server: example.com, port: 443, password: secret, network: xhttp, xhttp-opts: {download-settings: {server: other}}}]`)
	reject(xhttp + `"mode":"invalid"}}`)
	reject(xhttp + `"x_padding_bytes":"-1"}}`)
	reject(xhttp + `"session_placement":"body"}}`)
	reject(xhttp + `"xmux":{"max_connections":2,"max_concurrency":2}}}`)
	reject(xhttp + `"sc_max_each_post_bytes":1.5}}`)
	reject(`{"type":"hysteria2","server":"example.com","server_port":443,"password":"secret"}`)
	reject(hy2 + `"up_mbps":-1}`)
	reject(hy2 + `"down_mbps":-1}`)
	reject(fmt.Sprintf(hy2+`"up_mbps":%d}`, math.MaxInt/125000+1))
	reject(fmt.Sprintf(hy2+`"down_mbps":%d}`, math.MaxInt/125000+1))
	reject(clashHY2 + "up: -1}]")
	reject(clashHY2 + "down: -1}]")
	reject(clashHY2 + "up: 'invalid Mbps'}]")
	reject(clashWG + "reserved: [-1, 0, 255]}]")
	reject(clashWG + "reserved: [0, 256, 255]}]")
	reject(clashWG + "reserved: [0, 255]}]")
	reject(clashWG + "reserved: [0, 1, 2, 255]}]")
	reject(clashWG + "persistent-keepalive: '20-10'}]")
	reject(clashWG + "amnezia-wg-option: {jc: 'null'}}]")
	reject(clashWG + "amnezia-wg-option: {j1: '<b 0xff>'}}]")
	reject(wg + `"jc":-1}`)
	reject(wg + `"jc":1,"jmin":4294967295,"jmax":4294967295}`)
	reject(wg + `"jc":65535,"jmin":65507,"jmax":65507}`)
	reject(wg + `"i1":"<r 65507><t>"}`)
	reject(wg + `"h1":"20-10"}`)
	reject(wg + `"i1":"<b 0xff>\nreplace_peers=true"}`)
}

func TestPartialSubscription(t *testing.T) {
	const trojan = `{"type":"trojan","server":"example.com","server_port":443,"password":"secret"}`
	const xray = `{"protocol":"trojan","settings":{"servers":[{"address":"example.com","port":443,"password":"secret"}]}}`
	check := func(name, body string) {
		t.Helper()
		nodes, warning, err := ParseSubscription([]byte(body))
		if err != nil || len(nodes) != 1 || nodes[0].Server != "example.com" || warning == "" || strings.Contains(warning, "secret") {
			t.Fatalf("%s: nodes=%+v warning=%q err=%v", name, nodes, warning, err)
		}
	}
	check("clash", `proxies:
  - {type: trojan, server: example.com, port: 443, password: secret}
  - {type: tuic, server: example.com, port: 443, password: secret}
  - {type: trojan, port: [secret]}
  - {name: bad}`)
	check("clash JSON", `{"proxies":[{"type":"trojan","server":"example.com","port":443,"password":"secret"},{"type":"future-proxy"}]}`)
	check("clash flow", `{proxies: [{type: trojan, server: example.com, port: 443, password: secret}, {type: future-proxy}]}`)
	check("sing-box", `[`+trojan+`,{"type":"direct"},{"type":"future-proxy"},{"type":"trojan","server_port":"secret"},42,null,{}]`)
	check("base64 JSON", base64.StdEncoding.EncodeToString([]byte(`{"outbounds":[`+trojan+`,{"type":"future-proxy"}]}`)))
	check("xray", `[`+xray+`,{"protocol":"freedom"},{"protocol":"future-proxy"},{"protocol":"trojan","settings":{"servers":[{"port":"secret"}]}},42,null,{}]`)
	check("xray xhttp", `[{"protocol":"trojan","settings":{"servers":[{"address":"example.com","port":443,"password":"secret"}]},"streamSettings":{"network":"xhttp","xhttpSettings":null}},{}]`)
	check("sing-box xhttp", `[{"type":"vless","server":"example.com","server_port":443,"uuid":"uuid","transport":{"type":"xhttp"}},{}]`)
	check("vmess xhttp", "vmess://"+base64.StdEncoding.EncodeToString([]byte(`{"add":"example.com","port":443,"id":"uuid","net":"xhttp","extra":null}`))+"\nfuture://unsupported")
}

func TestSingBoxDetours(t *testing.T) {
	const ss = `{"type":"shadowsocks","method":"aes-128-gcm","password":"p","detour":"stls"}`
	const stls = `{"type":"shadowtls","tag":"stls","version":3,"server":"%s","server_port":443,"password":"p","tls":{"enabled":true}}`
	raw := `[{"outbounds":[` + ss + `,` + fmt.Sprintf(stls, "first.example") + `]},` +
		`{"outbounds":[` + fmt.Sprintf(stls, "second.example") + `,` + ss + `]}]`
	nodes, warning, err := ParseSubscription([]byte(raw))
	if err != nil || warning != "" || len(nodes) != 2 || nodes[0].Server != "first.example" || nodes[1].Server != "second.example" {
		t.Fatalf("detours crossed document boundaries: %+v, %q, %v", nodes, warning, err)
	}
}

func TestSingBoxDefaults(t *testing.T) {
	const vless = `"type":"vless","uuid":"uuid"`
	key := func(fields string) string {
		t.Helper()
		nodes, _, err := ParseSubscription([]byte(`{"server":"example.com","server_port":443,` + fields + `}`))
		if err != nil || len(nodes) != 1 {
			t.Fatalf("%s: %v", fields, err)
		}
		return outbound.ConfigKey(nodes[0])
	}
	check := func(fields, equivalent string) {
		t.Helper()
		if key(fields) != key(equivalent) {
			t.Fatalf("equivalent options changed configuration: %s", fields)
		}
	}
	check(vless, vless+`,"packet_encoding":"xudp"`)
	check(`"type":"shadowtls","password":"p","tls":{"enabled":true}`, `"type":"shadowtls","password":"p","tls":{"enabled":true},"version":1`)
	check(`"type":"vmess","uuid":"uuid"`, `"type":"vmess","uuid":"uuid","security":"auto"`)
	check(`"type":"socks"`, `"type":"socks","version":"5"`)
	check(`"type":"hysteria","tls":{"enabled":true},"auth_str":"pass"`, `"type":"hysteria","tls":{"enabled":true},"auth":"cGFzcw=="`)
	check(`"type":"http","tls":{"enabled":true}`, `"type":"http","tls":{"enabled":true,"server_name":"example.com"}`)
	if key(vless) == key(vless+`,"packet_encoding":""`) {
		t.Fatal("ignored explicit empty packet encoding")
	}
}

func TestParseXHTTPExtra(t *testing.T) {
	const raw = `{"mode":"packet-up","path":"/uploadfiles/","xPaddingKey":"_dc","xPaddingHeader":"X-Cache","xPaddingMethod":"tokenish","uplinkHTTPMethod":"GET","xPaddingObfsMode":true,"xPaddingPlacement":"queryInHeader"}`
	vmess := fmt.Appendf(nil, `{"add":"example.com","port":"443","id":"uuid","net":"xhttp","extra":%q}`, raw)
	check := func(uri string) {
		t.Helper()
		n, err := ParseURI(uri)
		if err != nil || n.Transport.Network != "xhttp" || n.Transport.Extra != raw {
			t.Fatalf("XHTTP extra for %s: %+v, %v", n.Protocol, n.Transport, err)
		}
	}
	check("vless://uuid@example.com:443?type=xhttp&extra=" + url.QueryEscape(raw))
	check("vmess://" + base64.StdEncoding.EncodeToString(vmess))
}

func TestParseH2Transport(t *testing.T) {
	const link = "vless://uuid@example.com:443?host=h2.example&path=/h2&"
	check := func(body string) {
		t.Helper()
		nodes, _, err := ParseSubscription([]byte(body))
		if err != nil || len(nodes) != 1 {
			t.Fatalf("%s: err=%v nodes=%+v", body, err, nodes)
		}
		if tr := nodes[0].Transport; tr.Network != "http" || tr.Host != "h2.example" || tr.Path != "/h2" {
			t.Fatalf("%s: unexpected transport: %+v", body, tr)
		}
	}
	check(link + "type=h2")
	check(link + "net=h2")
	check(link + "network=h2")
	check("proxies: [{type: vmess, server: 1.1.1.1, port: 443, uuid: uuid, network: h2, h2-opts: {host: [h2.example], path: /h2}}]")
}

func TestWireGuardReserved(t *testing.T) {
	const uri = "wg://private@example.com:51820?publickey=public&address=10.0.0.2/32&reserved="
	const clash = `proxies: [{type: wg, server: example.com, port: 51820, private-key: priv, public-key: pub, address: 10.0.0.2/32, reserved: `
	check := func(body string, want []byte) {
		t.Helper()
		nodes, _, err := ParseSubscription([]byte(body))
		var wg outbound.WireGuard
		if err != nil || len(nodes) != 1 || json.Unmarshal(nodes[0].WireGuard, &wg) != nil || !slices.Equal(wg.Reserved, want) {
			t.Fatalf("reserved %q: err=%v, got %v, want %v", body, err, wg.Reserved, want)
		}
	}
	check(uri+"1,2,3", []byte{1, 2, 3})
	check(uri+"+wAA", []byte{251, 0, 0})
	check(clash+"'1,2,3'}]", []byte{1, 2, 3})
	check(clash+"[0, 128, 255]}]", []byte{0, 128, 255})
	check(clash+"AID/}]", []byte{0, 128, 255})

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
	check := func(uri string) {
		t.Helper()
		n, err := ParseURI(uri)
		if err != nil || n.Auth.Password != "secret_token" {
			t.Fatalf("ParseURI(%q): auth=%q, %v", uri, n.Auth.Password, err)
		}
	}
	check("hysteria://example.com:443?auth=secret_token")
	check("hysteria://example.com:443?auth_str=secret_token")
	check("hysteria://secret_token@example.com:443")
	check("hysteria://:secret_token@example.com:443")
}

func TestParseClashFingerprints(t *testing.T) {
	yaml := "proxies:\n" +
		"  - {name: cert, type: trojan, server: example.com, port: 443, password: p, fingerprint: " + strings.Repeat("a", 64) + "}\n" +
		"  - {name: utls, type: trojan, server: example.com, port: 443, password: p, client-fingerprint: firefox, fingerprint: " + strings.Repeat("a", 64) + "}\n" +
		"  - {name: stls, type: shadow-tls, server: example.com, port: 443, password: p, server_name: cloud.example}\n"
	nodes, warning, err := ParseSubscription([]byte(yaml))
	if err != nil || len(nodes) != 1 || nodes[0].Protocol != domain.Shadow || warning == "" {
		t.Fatalf("unexpected nodes: %v, err=%v", nodes, err)
	}
}
