package parser

import (
	"errors"
	"net/url"
	"strings"

	"github.com/luynrs/justray/internal/domain"
)

var uriProtocols = map[string]domain.Proto{
	"vmess": domain.VMess, "vless": domain.VLESS, "trojan": domain.Trojan,
	"ss": domain.SS, "hysteria": domain.HY1, "hysteria2": domain.HY2, "hy2": domain.HY2,
	"tuic": domain.TUIC, "tuic5": domain.TUIC, "tuicv5": domain.TUIC,
	"anytls": domain.AnyTLS, "socks": domain.SOCKS, "socks5": domain.SOCKS,
	"wireguard": domain.WG, "wg": domain.WG, "vpn": domain.WG,
	"shadowtls": domain.Shadow, "shadow-tls": domain.Shadow, "stls": domain.Shadow,
	"http": domain.HTTP, "https": domain.HTTP,
}

var (
	ErrNotLink     = errors.New("not a share link")
	errUnsupported = errors.New("unsupported protocol")
)

func ParseURI(uri string) (domain.Node, error) {
	node, err := parse(strings.TrimSpace(uri))
	if err == nil {
		err = prepare(&node)
	}
	if err != nil {
		return domain.Node{}, err
	}
	return node, nil
}

func parse(uri string) (domain.Node, error) {
	scheme, _, found := strings.Cut(uri, "://")
	if !found {
		return domain.Node{}, ErrNotLink
	}
	protocol, ok := uriProtocols[strings.ToLower(scheme)]
	if !ok {
		return domain.Node{}, errUnsupported
	}
	var node domain.Node
	var err error
	switch protocol {
	case domain.SS:
		node, err = shadowsocks(uri)
	case domain.VMess:
		node, err = vmess(uri)
	case domain.WG:
		if strings.EqualFold(scheme, "vpn") {
			node, err = amnezia(uri)
		} else {
			node, err = wireguard(uri)
		}
	default:
		node, err = link(uri, protocol)
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		err = errors.New("invalid URI")
	}
	return node, err
}
