package parser

import (
	"cmp"
	"encoding/json"
	"errors"
	"strings"

	"github.com/sagernet/sing-box/option"
	SJSON "github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/common/json/badjson"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

type singboxOutbound struct {
	Type   string `json:"type"`
	Tag    string `json:"tag"`
	Detour string `json:"detour"`
	raw    json.RawMessage
}

func singbox(entry singboxOutbound, companions map[string]singboxOutbound) (domain.Node, error) {
	if strings.EqualFold(entry.Type, "wireguard") {
		return singboxWireGuard(entry)
	}
	var options option.Outbound
	err := SJSON.UnmarshalContext(outbound.Context, entry.raw, &options)
	if err != nil {
		return domain.Node{}, err
	}
	node := domain.Node{Name: entry.Tag, Protocol: domain.Proto(options.Type)}
	if server, ok := options.Options.(option.ServerOptionsWrapper); ok {
		address := server.TakeServerOptions()
		node.Server, node.Port = address.Server, int(address.ServerPort)
	}
	node.Name = cmp.Or(node.Name, node.Server)
	if err := metadata(&node, options.Options); err != nil {
		return domain.Node{}, err
	}
	options.Tag = "node"
	if entry.Detour != "" {
		companion, ok := companions[entry.Detour]
		if !ok || options.Type != "shadowsocks" {
			return domain.Node{}, errors.New("unsupported native outbound detour")
		}
		var stls option.Outbound
		err := SJSON.UnmarshalContext(outbound.Context, companion.raw, &stls)
		if err != nil {
			return domain.Node{}, err
		}
		if companion.Detour != "" {
			return domain.Node{}, errors.New("unsupported native outbound detour")
		}
		stls.Tag = "node-stls"
		wrapper := options.Options.(option.DialerOptionsWrapper)
		dialer := wrapper.TakeDialerOptions()
		dialer.Detour = stls.Tag
		wrapper.ReplaceDialerOptions(dialer)
		settings := stls.Options.(*option.ShadowTLSOutboundOptions)
		node.Server, node.Port = settings.Server, int(settings.ServerPort)
		raw, err := SJSON.Marshal(&stls)
		if err != nil {
			return domain.Node{}, err
		}
		node.Native = append(node.Native, raw)
	}
	raw, err := SJSON.Marshal(&options)
	if err != nil {
		return domain.Node{}, err
	}
	node.Native = append([]json.RawMessage{raw}, node.Native...)
	return node, nil
}

func metadata(node *domain.Node, options any) error {
	var transport *option.V2RayTransportOptions
	switch options := options.(type) {
	case *option.VLESSOutboundOptions:
		transport = options.Transport
	case *option.VMessOutboundOptions:
		transport = options.Transport
	case *option.TrojanOutboundOptions:
		transport = options.Transport
	case *option.HysteriaOutboundOptions:
		node.UpMbps, node.DownMbps = options.UpMbps, options.DownMbps
	case *option.Hysteria2OutboundOptions:
		node.UpMbps, node.DownMbps = options.UpMbps, options.DownMbps
	}
	if transport != nil {
		node.Transport.Network = transport.Type
	}
	return outbound.ValidateTransportOptions(transport)
}

func singboxWireGuard(entry singboxOutbound) (domain.Node, error) {
	if entry.Detour != "" {
		return domain.Node{}, errors.New("unsupported native endpoint detour")
	}
	var settings option.WireGuardEndpointOptions
	if err := badjson.UnmarshallExcludedContext(outbound.Context, entry.raw, entry, &settings); err != nil {
		return domain.Node{}, err
	}
	if len(settings.Peers) == 0 {
		return domain.Node{}, errors.New("wireguard: missing peer")
	}
	peer := settings.Peers[0]
	w := outbound.WireGuard{
		AmneziaWGOptions: settings.AmneziaWGOptions, PrivateKey: settings.PrivateKey, PeerPublicKey: peer.PublicKey, PreSharedKey: peer.PreSharedKey,
		Reserved: peer.Reserved, MTU: settings.MTU,
	}
	if peer.PersistentKeepaliveInterval != "" {
		w.PersistentKeepaliveInterval = &peer.PersistentKeepaliveInterval
	}
	for _, address := range settings.Address {
		w.Address = append(w.Address, address.String())
	}
	endpoint := option.Endpoint{Type: "wireguard", Tag: "node", Options: &settings}
	raw, err := SJSON.Marshal(&endpoint)
	if err != nil {
		return domain.Node{}, err
	}
	return w.Node(domain.Node{Name: cmp.Or(entry.Tag, peer.Address), Server: peer.Address, Port: int(peer.Port), Native: []json.RawMessage{raw}})
}
