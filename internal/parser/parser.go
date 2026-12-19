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

func IsLink(uri string) bool {
	uri = strings.TrimSpace(uri)
	scheme, _, found := strings.Cut(uri, "://")
	protocol, supported := uriProtocols[strings.ToLower(scheme)]
	if !found || !supported {
		return false
	}
	if protocol == domain.HTTP {
		u, err := url.Parse(uri)
		return err == nil && u.Host != "" && (u.Path == "" || u.Path == "/") &&
			(u.User != nil || u.Port() != "" && u.Fragment != "")
	}
	return true
}

func ParseURI(uri string) (domain.Node, error) {
	if !IsLink(uri) {
		return domain.Node{}, errors.New("unknown URI scheme")
	}
	node, err := parse(uri)
	if err == nil {
		err = prepare(&node)
	}
	if err != nil {
		return domain.Node{}, err
	}
	return node, nil
}

func parse(uri string) (domain.Node, error) {
	uri = strings.TrimSpace(uri)
	scheme, _, _ := strings.Cut(uri, "://")
	protocol := uriProtocols[strings.ToLower(scheme)]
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
