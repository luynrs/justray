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
			return nativeWireGuard(n, tag, importing)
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

func ProtocolName(n domain.Node) string {
	var w option.AmneziaWGOptions
	if n.Protocol == domain.WG && json.Unmarshal(n.WireGuard, &w) == nil && w.IsSet() {
		return "amneziawg"
	}
	return string(n.Protocol)
}

func Prepare(n domain.Node) (Config, string, error) {
	config, err := New(n, Tag)
	if err != nil {
		return Config{}, "", err
	}
	data, err := SJSON.MarshalContext(optionsContext, config)
	return config, string(data), err
}

func ConfigKey(n domain.Node) string {
	if _, key, err := Prepare(n); err == nil {
		return key
	}
	n.ID, n.Name = "", ""
	data, _ := json.Marshal(n)
	return string(data)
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

func nativeWireGuard(n *domain.Node, tag string, importing bool) (Config, error) {
	if len(n.Native) != 1 {
		return Config{}, errors.New("wireguard: expected single native endpoint")
	}
	var endpoint struct {
		Type string `json:"type"`
		Tag  string `json:"tag"`
		option.WireGuardEndpointOptions
	}
	if err := SJSON.UnmarshalDisallowUnknownFields(n.Native[0], &endpoint); err != nil {
		return Config{}, fmt.Errorf("wireguard: %w", err)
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
	if !importing {
		return Config{Endpoint: &option.Endpoint{Type: C.TypeWireGuard, Tag: tag, Options: wg}}, nil
	}

	peer := wg.Peers[0]
	n.Server, n.Port = peer.Address, int(peer.Port)
	n.Name = cmp.Or(n.Name, peer.Address)
	w := WireGuard{
		AmneziaWGOptions: wg.AmneziaWGOptions, PrivateKey: wg.PrivateKey, PeerPublicKey: peer.PublicKey,
		PreSharedKey: peer.PreSharedKey, Reserved: peer.Reserved, MTU: wg.MTU,
		PersistentKeepaliveInterval: peer.PersistentKeepaliveInterval,
	}
	for _, address := range wg.Address {
		w.Address = append(w.Address, address.String())
	}
	var err error
	*n, err = w.Node(*n)
	return Config{}, err
}

func native(n *domain.Node, tag string, importing bool) (Config, error) {
	if len(n.Native) > 2 {
		return Config{}, errors.New("unsupported native outbound chain")
	}
	outbounds := make([]option.Outbound, len(n.Native))
	for i, raw := range n.Native {
		if err := SJSON.UnmarshalContext(optionsContext, raw, &outbounds[i]); err != nil {
			return Config{}, fmt.Errorf("native: %w", err)
		}
		if err := checkNative(n, outbounds[i], importing); err != nil {
			return Config{}, err
		}
	}
	n.Name = cmp.Or(n.Name, n.Server)
	outbounds[0].Tag = tag
	if len(outbounds) == 2 {
		return nativeShadowTLS(outbounds[0], outbounds[1])
	}
	if wrapper, ok := outbounds[0].Options.(option.DialerOptionsWrapper); ok && wrapper.TakeDialerOptions().Detour != "" {
		return Config{}, errors.New("unsupported native outbound detour")
	}
	return Config{Outbounds: outbounds}, nil
}

func checkNative(n *domain.Node, out option.Outbound, importing bool) error {
	if err := validateResolver(out.Options); err != nil {
		return err
	}
	protocol := domain.Proto(out.Type)
	auth, shadow, transport := nativeSettings(n, out.Options)
	if err := validateAuth(protocol, auth, shadow); err != nil {
		return err
	}
	if transport != nil {
		n.Transport.Network = transport.Type
		if err := validateTransport(transport, importing); err != nil {
			return err
		}
	}
	if server, ok := out.Options.(option.ServerOptionsWrapper); ok {
		address := server.TakeServerOptions()
		n.Server, n.Port = address.Server, int(address.ServerPort)
	}
	var tls *option.OutboundTLSOptions
	if wrapper, ok := out.Options.(option.OutboundTLSOptionsWrapper); ok {
		tls = wrapper.TakeOutboundTLSOptions()
	}
	if tls == nil || !tls.Enabled {
		if requiresTLS(protocol) {
			return C.ErrTLSRequired
		}
		return nil
	}
	if tls.Insecure {
		return errInsecureTLS
	}
	tls.ServerName = cmp.Or(tls.ServerName, n.Server)
	return nil
}

func nativeSettings(n *domain.Node, options any) (auth domain.Auth, shadow *domain.ShadowTLS, transport *option.V2RayTransportOptions) {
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
		n.UpMbps, n.DownMbps = settings.UpMbps, settings.DownMbps
		if settings.AuthString != "" {
			settings.Auth, settings.AuthString = []byte(settings.AuthString), ""
		}
		auth.Password = string(settings.Auth)
	case *option.Hysteria2OutboundOptions:
		n.UpMbps, n.DownMbps = settings.UpMbps, settings.DownMbps
		auth.Password = settings.Password
	case *option.AnyTLSOutboundOptions:
		auth.Password = settings.Password
	case *option.ShadowsocksOutboundOptions:
		auth.Method, auth.Password = settings.Method, settings.Password
	case *option.ShadowTLSOutboundOptions:
		settings.Version = cmp.Or(settings.Version, 1)
		shadow = &domain.ShadowTLS{Version: settings.Version, Password: settings.Password}
	}
	return auth, shadow, transport
}

func nativeShadowTLS(main, companion option.Outbound) (Config, error) {
	ss, isSS := main.Options.(*option.ShadowsocksOutboundOptions)
	stls, isShadowTLS := companion.Options.(*option.ShadowTLSOutboundOptions)
	if !isSS || !isShadowTLS || ss.Detour == "" || ss.Detour != companion.Tag || stls.Detour != "" {
		return Config{}, errors.New("unsupported native outbound detour")
	}
	companion.Tag = main.Tag + "-stls"
	ss.Detour = companion.Tag
	if ss.Plugin == "" {
		ss.ServerOptions = stls.ServerOptions
	}
	return Config{Outbounds: []option.Outbound{companion, main}}, nil
}

type WireGuard struct {
	option.AmneziaWGOptions
	PrivateKey                  string          `json:"private_key,omitempty"`
	PeerPublicKey               string          `json:"peer_public_key,omitempty"`
	PreSharedKey                string          `json:"pre_shared_key,omitempty"`
	Address                     []string        `json:"address,omitempty"`
	Reserved                    []uint8         `json:"reserved,omitempty"`
	MTU                         uint32          `json:"mtu,omitempty"`
	PersistentKeepaliveInterval option.AWGRange `json:"persistent_keepalive_interval,omitempty"`
}

func (w WireGuard) Node(n domain.Node) (domain.Node, error) {
	raw, err := json.Marshal(w)
	n.Protocol, n.WireGuard = domain.WG, raw
	return n, err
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
			PersistentKeepaliveInterval: w.PersistentKeepaliveInterval,
		}},
	}
	if err := validateWireGuard(wg); err != nil {
		return nil, err
	}
	return &option.Endpoint{Type: C.TypeWireGuard, Tag: tag, Options: wg}, nil
}
