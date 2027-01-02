package parser

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sagernet/sing-box/option"
	"go.yaml.in/yaml/v3"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

type clashProxy struct {
	Name              string   `yaml:"name"`
	Type              string   `yaml:"type"`
	Server            string   `yaml:"server"`
	Port              int      `yaml:"port"`
	UUID              string   `yaml:"uuid"`
	AlterID           int      `yaml:"alterId"`
	Password          string   `yaml:"password"`
	Cipher            string   `yaml:"cipher"`
	Network           string   `yaml:"network"`
	TLS               bool     `yaml:"tls"`
	SkipCertVerify    bool     `yaml:"skip-cert-verify"`
	ServerName        string   `yaml:"server-name"`
	SNI               string   `yaml:"sni"`
	Flow              string   `yaml:"flow"`
	ClientFingerprint string   `yaml:"client-fingerprint"`
	Fingerprint       string   `yaml:"fingerprint"`
	ALPN              []string `yaml:"alpn"`
	Obfs              string   `yaml:"obfs"`
	ObfsPassword      string   `yaml:"obfs-password"`
	ObfsParam         string   `yaml:"obfs-param"`
	Username          string   `yaml:"username"`
	AuthStr           string   `yaml:"auth-str"`
	Version           int      `yaml:"version"`
	Up                mbps     `yaml:"up"`
	Down              mbps     `yaml:"down"`
	Congestion        string   `yaml:"congestion-controller"`
	UDPRelayMode      string   `yaml:"udp-relay-mode"`
	PacketEncoding    string   `yaml:"packet-encoding"`

	PrivateKey   string   `yaml:"private-key"`
	PublicKey    string   `yaml:"public-key"`
	PreSharedKey string   `yaml:"pre-shared-key"`
	IP           string   `yaml:"ip"`
	IPv6         string   `yaml:"ipv6"`
	Address      string   `yaml:"address"`
	Addresses    []string `yaml:"addresses"`
	MTU          uint32   `yaml:"mtu"`
	Reserved     reserved `yaml:"reserved"`

	AmneziaWG                   map[string]any  `yaml:"amnezia-wg-option"`
	PersistentKeepaliveInterval option.AWGRange `yaml:"persistent-keepalive"`

	Plugin        string              `yaml:"plugin"`
	PluginOpts    *clashShadowTLSOpts `yaml:"plugin-opts"`
	ShadowTLSOpts *clashShadowTLSOpts `yaml:"shadow-tls-opts"`

	WSOpts struct {
		Path             string            `yaml:"path"`
		Headers          map[string]string `yaml:"headers"`
		V2rayHTTPUpgrade bool              `yaml:"v2ray-http-upgrade"`
	} `yaml:"ws-opts"`
	GRPCOpts struct {
		ServiceName string `yaml:"service-name"`
	} `yaml:"grpc-opts"`
	H2Opts struct {
		Host []string `yaml:"host"`
		Path string   `yaml:"path"`
	} `yaml:"h2-opts"`
	XHTTPOpts   xhttpYAML `yaml:"xhttp-opts"`
	RealityOpts *struct {
		PublicKey   string `yaml:"public-key"`
		ShortID     string `yaml:"short-id"`
		Fingerprint string `yaml:"fingerprint"`
	} `yaml:"reality-opts"`
}

var clashAliases = map[string]string{
	"skip_cert_verify":  "skip-cert-verify",
	"servername":        "server-name",
	"server_name":       "server-name",
	"grpc-service-name": "service-name",
	"publicKey":         "public-key",
	"public_key":        "public-key",
	"shortId":           "short-id",
	"short_id":          "short-id",
}

func normalizeClashYAML(node *yaml.Node) {
	if node.Kind != yaml.MappingNode {
		return
	}
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		seen[node.Content[i].Value] = true
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if canonical := clashAliases[key]; canonical != "" && !seen[canonical] {
			node.Content[i].Value = canonical
			seen[canonical] = true
		}
		if key == "grpc-opts" || key == "reality-opts" || key == "plugin-opts" || key == "shadow-tls-opts" {
			normalizeClashYAML(node.Content[i+1])
		}
	}
}

type xhttpYAML domain.Transport

func (x *xhttpYAML) UnmarshalYAML(node *yaml.Node) error {
	var fields map[string]any
	if err := node.Decode(&fields); err != nil {
		return err
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	x.Extra = string(data)
	x.Path, _ = fields["path"].(string)
	x.Host, _ = fields["host"].(string)
	x.Mode, _ = fields["mode"].(string)
	return nil
}

// clash/mihomo "proxies:" list
func (r *parseResult) clash(entries []yaml.Node) {
	for _, entry := range entries {
		normalizeClashYAML(&entry)
		var proxy clashProxy
		if entry.Decode(&proxy) != nil || proxy.Type == "" {
			r.add(domain.Node{}, errors.New("clash: invalid proxy fields"))
			continue
		}
		r.add(clash(proxy))
	}
}

func clash(p clashProxy) (domain.Node, error) {
	n := domain.Node{
		Name:   cmp.Or(p.Name, p.Server),
		Server: p.Server,
		Port:   p.Port,
	}
	fp, insecure := fingerprint(p.Fingerprint, p.SkipCertVerify)
	tlsConfig := &domain.TLS{
		SNI:         cmp.Or(p.SNI, p.ServerName, hostHeader(p.WSOpts.Headers), p.Server),
		ALPN:        p.ALPN,
		Fingerprint: cmp.Or(p.ClientFingerprint, fp),
		Insecure:    insecure,
	}

	switch strings.ToLower(p.Type) {
	case "vless":
		n.Protocol = domain.VLESS
		n.Auth = domain.Auth{UUID: p.UUID, Flow: p.Flow}
		n.Transport = clashTransport(p)
		n.PacketEncoding = p.PacketEncoding
		if p.TLS || p.RealityOpts != nil {
			n.TLS = tlsConfig
		}
		if p.RealityOpts != nil {
			tlsConfig.Fingerprint = cmp.Or(tlsConfig.Fingerprint, p.RealityOpts.Fingerprint)
			n.Reality = &domain.Reality{
				PublicKey: p.RealityOpts.PublicKey,
				ShortID:   p.RealityOpts.ShortID,
			}
		}

	case "vmess":
		n.Protocol = domain.VMess
		n.Auth = domain.Auth{UUID: p.UUID, AlterID: p.AlterID, Method: strings.ToLower(cmp.Or(p.Cipher, "auto"))}
		n.Transport = clashTransport(p)
		n.PacketEncoding = p.PacketEncoding
		if p.TLS {
			n.TLS = tlsConfig
		}

	case "trojan":
		n.Protocol = domain.Trojan
		n.Auth = domain.Auth{Password: p.Password}
		n.Transport = clashTransport(p)
		n.TLS = tlsConfig

	case "ss", "shadowsocks":
		return clashShadowsocks(n, p, tlsConfig)

	case "shadow-tls", "shadowtls", "stls":
		n.Protocol = domain.Shadow
		n.TLS = tlsConfig
		n.ShadowTLS = &domain.ShadowTLS{
			Version:  cmp.Or(p.Version, 3),
			Password: cmp.Or(p.Password, p.AuthStr),
			SNI:      tlsConfig.SNI,
		}

	case "hysteria2", "hy2":
		n.Protocol = domain.HY2
		n.Auth = domain.Auth{Password: p.Password}
		n.UpMbps, n.DownMbps = int(p.Up), int(p.Down)
		n.TLS = tlsConfig
		n.Obfs, n.ObfsPassword = hysteria2Obfs(p.Obfs, cmp.Or(p.ObfsPassword, p.ObfsParam))

	case "hysteria", "hy", "hy1":
		n.Protocol = domain.HY1
		n.Auth = domain.Auth{Password: cmp.Or(p.AuthStr, p.Password)}
		n.TLS = tlsConfig
		n.ObfsPassword = hysteriaObfs(p.Obfs, cmp.Or(p.ObfsPassword, p.ObfsParam))
		n.UpMbps, n.DownMbps = cmp.Or(int(p.Up), 100), cmp.Or(int(p.Down), 100)

	case "tuic", "tuic5", "tuic-v5", "tuicv5":
		n.Protocol = domain.TUIC
		n.Auth = domain.Auth{UUID: p.UUID, Password: p.Password}
		n.TLS = tlsConfig
		if len(n.TLS.ALPN) == 0 {
			n.TLS.ALPN = []string{"h3"}
		}
		n.Congestion = cmp.Or(p.Congestion, "bbr")
		n.UDPRelayMode = cmp.Or(p.UDPRelayMode, "native")

	case "anytls":
		n.Protocol = domain.AnyTLS
		n.Auth = domain.Auth{Password: p.Password}
		n.TLS = tlsConfig

	case "socks5", "socks":
		n.Protocol = domain.SOCKS
		n.Auth = domain.Auth{Username: p.Username, Password: p.Password}
		if p.TLS {
			n.TLS = tlsConfig
		}

	case "http", "https":
		n.Protocol = domain.HTTP
		n.Auth = domain.Auth{Username: p.Username, Password: p.Password}
		if p.TLS || strings.EqualFold(p.Type, "https") {
			n.TLS = tlsConfig
		}

	case "wireguard", "wg":
		return clashWireGuard(n, p)

	default:
		return domain.Node{}, errUnsupported
	}
	return n, nil
}

func clashShadowsocks(n domain.Node, p clashProxy, tlsConfig *domain.TLS) (domain.Node, error) {
	n.Protocol = domain.SS
	n.Auth = domain.Auth{Method: p.Cipher, Password: p.Password}
	plugin := strings.ToLower(strings.TrimSpace(p.Plugin))
	switch {
	case strings.Contains(plugin, ";"):
		return domain.Node{}, errors.New("clash: inline plugin options are not supported")
	case plugin != "" && plugin != "shadow-tls":
		return domain.Node{}, fmt.Errorf("clash: unsupported plugin: %s", p.Plugin)
	case plugin == "" && p.ShadowTLSOpts == nil:
		return n, nil
	}
	opts := cmp.Or(p.PluginOpts, p.ShadowTLSOpts)
	if opts == nil {
		return domain.Node{}, errors.New("shadowtls: missing settings")
	}
	if opts.Fingerprint != "" {
		return domain.Node{}, errors.New("shadowtls: certificate fingerprint is not supported")
	}
	n.ShadowTLS = &domain.ShadowTLS{
		Version:  cmp.Or(opts.Version, 3),
		Password: opts.Password,
		SNI:      cmp.Or(opts.Host, opts.SNI, p.Server),
	}
	n.TLS = tlsConfig
	n.TLS.SNI = n.ShadowTLS.SNI
	n.TLS.Insecure = n.TLS.Insecure || opts.SkipCertVerify
	return n, nil
}

func clashWireGuard(n domain.Node, p clashProxy) (domain.Node, error) {
	awgOptions, err := amneziaWG(p.AmneziaWG)
	if err != nil {
		return domain.Node{}, err
	}
	addr := addresses(cmp.Or(p.IP, p.Address), p.IPv6)
	if len(addr) == 0 {
		for _, a := range p.Addresses {
			addr = append(addr, addresses(a, "")...)
		}
	}
	return outbound.WireGuard{
		AmneziaWGOptions:            awgOptions,
		PersistentKeepaliveInterval: p.PersistentKeepaliveInterval,
		PrivateKey:                  p.PrivateKey,
		PeerPublicKey:               p.PublicKey,
		PreSharedKey:                p.PreSharedKey,
		Address:                     addr,
		Reserved:                    p.Reserved,
		MTU:                         p.MTU,
	}.Node(n)
}

type mbps int

func (m *mbps) UnmarshalYAML(node *yaml.Node) error {
	value, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(node.Value)), " ")
	parsed, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(value, "mbps")))
	if err != nil || parsed < 0 {
		return errors.New("invalid bandwidth")
	}
	*m = mbps(parsed)
	return nil
}

type reserved []uint8

func (r *reserved) UnmarshalYAML(node *yaml.Node) error {
	var data []uint8
	if node.Kind == yaml.SequenceNode {
		if err := node.Decode(&data); err != nil {
			return err
		}
	} else {
		data = parseReserved(node.Value)
	}
	if len(data) != 3 {
		return fmt.Errorf("invalid reserved bytes (expected 3): %d", len(data))
	}
	*r = data
	return nil
}

type clashShadowTLSOpts struct {
	Host           string `yaml:"host"`
	SNI            string `yaml:"sni"`
	Password       string `yaml:"password"`
	Version        int    `yaml:"version"`
	SkipCertVerify bool   `yaml:"skip-cert-verify"`
	Fingerprint    string `yaml:"fingerprint"`
}

func clashTransport(p clashProxy) domain.Transport {
	t := domain.Transport{Network: strings.ToLower(cmp.Or(p.Network, "tcp"))}
	switch t.Network {
	case "ws", "httpupgrade":
		ws := p.WSOpts
		if t.Network == "httpupgrade" || ws.V2rayHTTPUpgrade {
			return httpUpgrade(ws.Path, "", ws.Headers)
		}
		t.Path, t.Host = ws.Path, hostHeader(ws.Headers)
	case "grpc":
		t.ServiceName = p.GRPCOpts.ServiceName
	case "h2": // sing-box uses "http" for h2
		t.Network, t.Path, t.Host = "http", p.H2Opts.Path, cmp.Or(p.H2Opts.Host...)
	case "xhttp", "splithttp":
		t = domain.Transport(p.XHTTPOpts)
		t.Network = "xhttp"
	}
	return t
}
