package outbound

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	boxendpoint "github.com/sagernet/sing-box/adapter/endpoint"
	boxoutbound "github.com/sagernet/sing-box/adapter/outbound"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/anytls"
	"github.com/sagernet/sing-box/protocol/direct"
	"github.com/sagernet/sing-box/protocol/http"
	"github.com/sagernet/sing-box/protocol/hysteria"
	"github.com/sagernet/sing-box/protocol/hysteria2"
	"github.com/sagernet/sing-box/protocol/shadowsocks"
	"github.com/sagernet/sing-box/protocol/shadowtls"
	"github.com/sagernet/sing-box/protocol/socks"
	"github.com/sagernet/sing-box/protocol/trojan"
	"github.com/sagernet/sing-box/protocol/tuic"
	"github.com/sagernet/sing-box/protocol/vless"
	"github.com/sagernet/sing-box/protocol/vmess"
	protocolwireguard "github.com/sagernet/sing-box/protocol/wireguard"
	SJSON "github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/service"

	"github.com/luynrs/justray/internal/domain"
)

const Tag = "proxy-node"

type Config struct {
	Endpoint  *option.Endpoint  `json:"endpoint,omitempty"`
	Outbounds []option.Outbound `json:"outbounds,omitempty"`
}

func New(n domain.Node, tag string) (Config, error) {
	return build(&n, tag, false)
}

func build(n *domain.Node, tag string, importing bool) (Config, error) {
	if len(n.Native) > 0 {
		if n.Protocol == domain.WG {
			if len(n.Native) != 1 {
				return Config{}, errors.New("wireguard: expected single native endpoint")
			}
			var endpoint struct {
				Type string `json:"type"`
				Tag  string `json:"tag"`
				option.WireGuardEndpointOptions
			}
			if err := SJSON.UnmarshalDisallowUnknownFields(n.Native[0], &endpoint); err != nil {
				return Config{}, err
			}
			if !strings.EqualFold(endpoint.Type, C.TypeWireGuard) {
				return Config{}, errors.New("wireguard: invalid native endpoint")
			}
			wg := &endpoint.WireGuardEndpointOptions
			if wg.Detour != "" {
				return Config{}, errors.New("unsupported native endpoint detour")
			}
			if err := validateResolver(wg); err != nil {
				return Config{}, err
			}
			if err := validateWireGuard(wg); err != nil {
				return Config{}, err
			}
			if importing {
				peer := wg.Peers[0]
				n.Server, n.Port = peer.Address, int(peer.Port)
				n.Name = cmp.Or(n.Name, peer.Address)
				w := WireGuard{
					AmneziaWGOptions: wg.AmneziaWGOptions, PrivateKey: wg.PrivateKey, PeerPublicKey: peer.PublicKey,
					PreSharedKey: peer.PreSharedKey, Reserved: peer.Reserved, MTU: wg.MTU,
				}
				if peer.PersistentKeepaliveInterval != "" {
					w.PersistentKeepaliveInterval = &peer.PersistentKeepaliveInterval
				}
				for _, address := range wg.Address {
					w.Address = append(w.Address, address.String())
				}
				var err error
				*n, err = w.Node(*n)
				return Config{}, err
			}
			return Config{Endpoint: &option.Endpoint{Type: C.TypeWireGuard, Tag: tag, Options: wg}}, nil
		}
		return native(n, tag, importing)
	}
	if !domain.ValidPort(n.Port) {
		return Config{}, fmt.Errorf("%s: port out of range: %d", n.Protocol, n.Port)
	}
	if n.TLS != nil && n.TLS.Insecure {
		return Config{}, errInsecureTLS
	}
	if err := validateAuth(n.Protocol, n.Auth, n.ShadowTLS); err != nil {
		return Config{}, err
	}
	tr, err := transport(*n)
	if err != nil {
		return Config{}, err
	}
	if err := validateTransport(tr, importing); err != nil {
		return Config{}, err
	}
	if n.Protocol == domain.WG {
		ep, err := wireguard(*n, tag)
		return Config{Endpoint: ep}, err
	}
	if importing {
		return Config{}, nil
	}
	server := option.ServerOptions{Server: n.Server, ServerPort: uint16(n.Port)}
	options, err := proxy(*n, tr)
	if err != nil {
		return Config{}, err
	}
	options.ReplaceServerOptions(server)
	main := option.Outbound{Type: string(n.Protocol), Tag: tag, Options: options}
	if ss, ok := options.(*option.ShadowsocksOutboundOptions); ok && n.ShadowTLS != nil {
		stls := shadowTLS(*n)
		stls.ServerOptions = server
		ss.Detour = tag + "-stls"
		return Config{Outbounds: []option.Outbound{{Type: C.TypeShadowTLS, Tag: ss.Detour, Options: stls}, main}}, nil
	}
	return Config{Outbounds: []option.Outbound{main}}, nil
}

func proxy(n domain.Node, transport *option.V2RayTransportOptions) (option.ServerOptionsWrapper, error) {
	var options interface {
		option.ServerOptionsWrapper
		option.OutboundTLSOptionsWrapper
	}
	switch n.Protocol {
	case domain.VLESS:
		options = &option.VLESSOutboundOptions{
			UUID: n.Auth.UUID, Flow: n.Auth.Flow, PacketEncoding: new(cmp.Or(n.PacketEncoding, "xudp")), Transport: transport,
		}
	case domain.VMess:
		options = &option.VMessOutboundOptions{
			UUID: n.Auth.UUID, Security: cmp.Or(n.Auth.Method, "auto"), AlterId: n.Auth.AlterID,
			PacketEncoding: cmp.Or(n.PacketEncoding, "xudp"), Transport: transport,
		}
	case domain.Trojan:
		options = &option.TrojanOutboundOptions{Password: n.Auth.Password, Transport: transport}
	case domain.SS:
		return &option.ShadowsocksOutboundOptions{Method: n.Auth.Method, Password: n.Auth.Password}, nil
	case domain.Shadow:
		return shadowTLS(n), nil
	case domain.HY2:
		hy2 := &option.Hysteria2OutboundOptions{UpMbps: n.UpMbps, DownMbps: n.DownMbps, Password: n.Auth.Password}
		if n.Obfs != "" {
			hy2.Obfs = &option.Hysteria2Obfs{Type: n.Obfs, Password: n.ObfsPassword}
		}
		options = hy2
	case domain.HY1:
		options = &option.HysteriaOutboundOptions{
			Auth: []byte(n.Auth.Password), UpMbps: n.UpMbps, DownMbps: n.DownMbps, Obfs: n.ObfsPassword,
		}
	case domain.TUIC:
		options = &option.TUICOutboundOptions{
			UUID: n.Auth.UUID, Password: n.Auth.Password, CongestionControl: n.Congestion, UDPRelayMode: n.UDPRelayMode,
		}
	case domain.AnyTLS:
		options = &option.AnyTLSOutboundOptions{Password: n.Auth.Password}
	case domain.SOCKS:
		return &option.SOCKSOutboundOptions{Version: "5", Username: n.Auth.Username, Password: n.Auth.Password}, nil
	case domain.HTTP:
		options = &option.HTTPOutboundOptions{Username: n.Auth.Username, Password: n.Auth.Password}
	default:
		return nil, fmt.Errorf("unsupported protocol: %s", n.Protocol)
	}
	options.ReplaceOutboundTLSOptions(tlsOptions(n))
	return options, nil
}

func shadowTLS(n domain.Node) *option.ShadowTLSOutboundOptions {
	return &option.ShadowTLSOutboundOptions{
		Version: cmp.Or(n.ShadowTLS.Version, 1), Password: n.ShadowTLS.Password,
		TLS: tlsOptions(n),
	}
}

type WireGuard struct {
	option.AmneziaWGOptions
	PrivateKey                  string           `json:"private_key,omitempty"`
	PeerPublicKey               string           `json:"peer_public_key,omitempty"`
	PreSharedKey                string           `json:"pre_shared_key,omitempty"`
	Address                     []string         `json:"address,omitempty"`
	Reserved                    []uint8          `json:"reserved,omitempty"`
	MTU                         uint32           `json:"mtu,omitempty"`
	PersistentKeepaliveInterval *option.AWGRange `json:"persistent_keepalive_interval,omitempty"`
}

func (w WireGuard) Node(n domain.Node) (domain.Node, error) {
	raw, err := json.Marshal(w)
	n.Protocol, n.WireGuard = domain.WG, raw
	return n, err
}

func ProtocolName(n domain.Node) string {
	var w option.AmneziaWGOptions
	if n.Protocol == domain.WG && json.Unmarshal(n.WireGuard, &w) == nil && w.IsSet() {
		return "amneziawg"
	}
	return string(n.Protocol)
}

func wireguard(n domain.Node, tag string) (*option.Endpoint, error) {
	var w WireGuard
	if err := json.Unmarshal(n.WireGuard, &w); err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	address := make([]netip.Prefix, 0, len(w.Address))
	for _, s := range w.Address {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("wireguard: %w", err)
		}
		address = append(address, p)
	}
	var keepalive option.AWGRange
	if w.PersistentKeepaliveInterval != nil {
		keepalive = *w.PersistentKeepaliveInterval
	}
	wg := &option.WireGuardEndpointOptions{
		AmneziaWGOptions: w.AmneziaWGOptions,
		Address:          address,
		PrivateKey:       w.PrivateKey,
		MTU:              w.MTU,
		Peers: []option.WireGuardPeer{{
			Address:                     n.Server,
			Port:                        uint16(n.Port),
			PublicKey:                   w.PeerPublicKey,
			PreSharedKey:                w.PreSharedKey,
			AllowedIPs:                  []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")},
			Reserved:                    w.Reserved,
			PersistentKeepaliveInterval: keepalive,
		}},
	}
	if err := validateWireGuard(wg); err != nil {
		return nil, err
	}
	return &option.Endpoint{Type: C.TypeWireGuard, Tag: tag, Options: wg}, nil
}

func Registry() *boxoutbound.Registry {
	registry := boxoutbound.NewRegistry()
	direct.RegisterOutbound(registry)
	vless.RegisterOutbound(registry)
	vmess.RegisterOutbound(registry)
	trojan.RegisterOutbound(registry)
	shadowsocks.RegisterOutbound(registry)
	shadowtls.RegisterOutbound(registry)
	hysteria.RegisterOutbound(registry)
	hysteria2.RegisterOutbound(registry)
	tuic.RegisterOutbound(registry)
	anytls.RegisterOutbound(registry)
	socks.RegisterOutbound(registry)
	http.RegisterOutbound(registry)
	return registry
}

func EndpointRegistry() *boxendpoint.Registry {
	registry := boxendpoint.NewRegistry()
	protocolwireguard.RegisterEndpoint(registry)
	return registry
}

var optionsContext = service.ContextWith[option.OutboundOptionsRegistry](context.Background(), Registry())

func native(node *domain.Node, tag string, importing bool) (Config, error) {
	if len(node.Native) > 2 {
		return Config{}, errors.New("unsupported native outbound chain")
	}
	outbounds := make([]option.Outbound, len(node.Native))
	for i, raw := range node.Native {
		out := &outbounds[i]
		if err := SJSON.UnmarshalContext(optionsContext, raw, out); err != nil {
			return Config{}, err
		}
		if err := validateResolver(out.Options); err != nil {
			return Config{}, err
		}
		protocol, options := domain.Proto(out.Type), out.Options
		var auth domain.Auth
		var shadow *domain.ShadowTLS
		var transport *option.V2RayTransportOptions
		switch settings := options.(type) {
		case *option.VLESSOutboundOptions:
			if settings.PacketEncoding == nil {
				settings.PacketEncoding = new("xudp")
			}
			auth.UUID, transport = settings.UUID, settings.Transport
		case *option.VMessOutboundOptions:
			settings.Security = cmp.Or(settings.Security, "auto")
			auth.UUID, transport = settings.UUID, settings.Transport
		case *option.SOCKSOutboundOptions:
			settings.Version = cmp.Or(settings.Version, "5")
		case *option.TUICOutboundOptions:
			auth.UUID = settings.UUID
		case *option.TrojanOutboundOptions:
			auth.Password, transport = settings.Password, settings.Transport
		case *option.HysteriaOutboundOptions:
			node.UpMbps, node.DownMbps = settings.UpMbps, settings.DownMbps
			if settings.AuthString != "" {
				settings.Auth, settings.AuthString = []byte(settings.AuthString), ""
			}
			auth.Password = string(settings.Auth)
		case *option.Hysteria2OutboundOptions:
			node.UpMbps, node.DownMbps = settings.UpMbps, settings.DownMbps
			auth.Password = settings.Password
		case *option.AnyTLSOutboundOptions:
			auth.Password = settings.Password
		case *option.ShadowsocksOutboundOptions:
			auth.Method, auth.Password = settings.Method, settings.Password
		case *option.ShadowTLSOutboundOptions:
			settings.Version = cmp.Or(settings.Version, 1)
			shadow = &domain.ShadowTLS{Version: settings.Version, Password: settings.Password}
		}
		if err := validateAuth(protocol, auth, shadow); err != nil {
			return Config{}, err
		}
		if transport != nil {
			node.Transport.Network = transport.Type
			if err := validateTransport(transport, importing); err != nil {
				return Config{}, err
			}
		}
		if server, ok := options.(option.ServerOptionsWrapper); ok {
			address := server.TakeServerOptions()
			node.Server, node.Port = address.Server, int(address.ServerPort)
		}
		var tls *option.OutboundTLSOptions
		if wrapper, ok := options.(option.OutboundTLSOptionsWrapper); ok {
			tls = wrapper.TakeOutboundTLSOptions()
		}
		if tls != nil && tls.Enabled {
			if tls.Insecure {
				return Config{}, errInsecureTLS
			}
			tls.ServerName = cmp.Or(tls.ServerName, node.Server)
		} else if requiresTLS(protocol) {
			return Config{}, C.ErrTLSRequired
		}
	}
	node.Name = cmp.Or(node.Name, node.Server)
	outbounds[0].Tag = tag
	if len(outbounds) == 1 {
		if wrapper, ok := outbounds[0].Options.(option.DialerOptionsWrapper); ok && wrapper.TakeDialerOptions().Detour != "" {
			return Config{}, errors.New("unsupported native outbound detour")
		}
		return Config{Outbounds: outbounds}, nil
	}
	main, companion := outbounds[0], outbounds[1]
	ss, isSS := main.Options.(*option.ShadowsocksOutboundOptions)
	stls, isShadowTLS := companion.Options.(*option.ShadowTLSOutboundOptions)
	if !isSS || !isShadowTLS || ss.Detour == "" || ss.Detour != companion.Tag || stls.Detour != "" {
		return Config{}, errors.New("unsupported native outbound detour")
	}
	companion.Tag = tag + "-stls"
	ss.Detour = companion.Tag
	if ss.Plugin == "" {
		ss.ServerOptions = stls.ServerOptions
	}
	outbounds[0], outbounds[1] = companion, main
	return Config{Outbounds: outbounds}, nil
}

func Prepare(node domain.Node) (Config, string, error) {
	config, err := New(node, Tag)
	if err != nil {
		return Config{}, "", err
	}
	data, err := SJSON.MarshalContext(optionsContext, config)
	return config, string(data), err
}

func ConfigKey(node domain.Node) string {
	if _, key, err := Prepare(node); err == nil {
		return key
	}
	node.ID, node.Name = "", ""
	data, _ := json.Marshal(node)
	return string(data)
}
