package outbound

import (
	"cmp"
	"fmt"
	"net/netip"
	"strings"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	SJSON "github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/common/json/badoption"

	"github.com/luynrs/justray/internal/domain"
)

func transport(n domain.Node) (*option.V2RayTransportOptions, error) {
	if n.Transport.Network == "" || n.Transport.Network == "tcp" {
		if n.Transport.Mode != "" && !strings.EqualFold(n.Transport.Mode, "none") {
			return nil, fmt.Errorf("tcp: unsupported header type: %s", n.Transport.Mode)
		}
		return nil, nil
	}
	if n.Protocol != domain.VLESS && n.Protocol != domain.VMess && n.Protocol != domain.Trojan {
		return nil, fmt.Errorf("%s: unsupported transport: %s", n.Protocol, n.Transport.Network)
	}
	switch n.Transport.Network {
	case "xhttp", "splithttp":
		options, err := xhttp(n.Transport)
		if err != nil {
			return nil, err
		}
		return &option.V2RayTransportOptions{Type: C.V2RayTransportTypeXHTTP, XHTTPOptions: options}, nil
	case "ws":
		ws := option.V2RayWebsocketOptions{Path: n.Transport.Path}
		if n.Transport.Host != "" {
			ws.Headers = badoption.HTTPHeader{"Host": {n.Transport.Host}}
		}
		return &option.V2RayTransportOptions{Type: C.V2RayTransportTypeWebsocket, WebsocketOptions: ws}, nil
	case "grpc":
		return &option.V2RayTransportOptions{
			Type:        C.V2RayTransportTypeGRPC,
			GRPCOptions: option.V2RayGRPCOptions{ServiceName: n.Transport.ServiceName},
		}, nil
	case "http":
		if n.Transport.Host == "" {
			if _, err := netip.ParseAddr(n.Server); err != nil {
				n.Transport.Host = n.Server
			}
		}
		h := option.V2RayHTTPOptions{Path: n.Transport.Path}
		if n.Transport.Host != "" {
			h.Host = badoption.Listable[string]{n.Transport.Host}
		}
		return &option.V2RayTransportOptions{Type: C.V2RayTransportTypeHTTP, HTTPOptions: h}, nil
	case "httpupgrade":
		var options option.V2RayHTTPUpgradeOptions
		if n.Transport.Extra != "" {
			if err := SJSON.Unmarshal([]byte(n.Transport.Extra), &options); err != nil {
				return nil, fmt.Errorf("httpupgrade: %w", err)
			}
		}
		options.Path, options.Host = cmp.Or(n.Transport.Path, options.Path), cmp.Or(n.Transport.Host, options.Host)
		return &option.V2RayTransportOptions{Type: C.V2RayTransportTypeHTTPUpgrade, HTTPUpgradeOptions: options}, nil
	}
	return nil, fmt.Errorf("%s: unsupported transport: %s", n.Protocol, n.Transport.Network)
}
