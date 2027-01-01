package parser

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/luynrs/justray/internal/domain"
)

func link(uri string, protocol domain.Proto) (domain.Node, error) {
	parsedURL, err := url.Parse(uri)
	if protocol == domain.HTTP && (err != nil || parsedURL.Host == "" ||
		parsedURL.Path != "" && parsedURL.Path != "/" ||
		parsedURL.User == nil && (parsedURL.Port() == "" || parsedURL.Fragment == "")) {
		return domain.Node{}, ErrNotLink
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("%s: %w", protocol, err)
	}
	if protocol == domain.HTTP && parsedURL.Port() == "" { // only proxy links may omit the port
		port := "80"
		if parsedURL.Scheme == "https" {
			port = "443"
		}
		parsedURL.Host = net.JoinHostPort(parsedURL.Hostname(), port)
	}
	host, port, err := hostPort(parsedURL.Host)
	if err != nil {
		return domain.Node{}, fmt.Errorf("%s: invalid host or port", protocol)
	}
	query := parsedURL.Query()
	node := domain.Node{
		Name:     cmp.Or(parsedURL.Fragment, host),
		Protocol: protocol,
		Server:   host,
		Port:     port,
	}
	switch protocol {
	case domain.VLESS:
		err = vlessLink(&node, parsedURL, query)
	case domain.Trojan, domain.AnyTLS:
		node.Auth.Password = cmp.Or(password(parsedURL), param(query, "password", "auth"))
		if protocol == domain.Trojan {
			node.Transport = transport(query)
		}
		if protocol == domain.AnyTLS || !strings.EqualFold(query.Get("security"), "none") {
			node.TLS = tls(query, host)
		}
	case domain.HY1:
		node.Auth.Password = cmp.Or(password(parsedURL), param(query, "auth", "auth_str", "password"))
		node.TLS = tls(query, host)
		node.ObfsPassword = hysteriaObfs(query.Get("obfs"), param(query, "obfsParam", "obfs_param", "obfs-param"))
		if node.UpMbps, err = linkInt(query, "upmbps", 100); err == nil {
			node.DownMbps, err = linkInt(query, "downmbps", 100)
		}
	case domain.HY2:
		auth, _ := url.PathUnescape(strings.TrimPrefix(parsedURL.User.String(), ":"))
		node.Auth.Password = cmp.Or(auth, param(query, "auth", "password"))
		node.TLS = tls(query, host)
		obfsPassword := param(query, "obfs-password", "obfs_password", "obfs-param", "obfsparam")
		node.Obfs, node.ObfsPassword = hysteria2Obfs(query.Get("obfs"), obfsPassword)
	case domain.HTTP, domain.SOCKS:
		node.Auth.Username = parsedURL.User.Username()
		node.Auth.Password, _ = parsedURL.User.Password()
		if protocol == domain.SOCKS && node.Auth.Password == "" && node.Auth.Username != "" {
			node.Auth.Username, node.Auth.Password = credentials(node.Auth.Username)
		}
		if protocol == domain.HTTP && (parsedURL.Scheme == "https" || truthy(query.Get("tls")) || strings.EqualFold(query.Get("security"), "tls")) {
			node.TLS = tls(query, host)
		}
	case domain.TUIC:
		node.Auth.UUID = parsedURL.User.Username()
		userPassword, _ := parsedURL.User.Password()
		node.Auth.Password = cmp.Or(userPassword, query.Get("password"))
		node.TLS = tls(query, host)
		if len(node.TLS.ALPN) == 0 {
			node.TLS.ALPN = []string{"h3"}
		}
		node.Congestion = cmp.Or(param(query, "congestion_control", "congestion-control", "congestion"), "bbr")
		node.UDPRelayMode = cmp.Or(param(query, "udp_relay_mode", "udp-relay-mode"), "native")
	case domain.Shadow:
		node.TLS = tls(query, cmp.Or(query.Get("host"), host))
		node.ShadowTLS = &domain.ShadowTLS{Password: cmp.Or(password(parsedURL), param(query, "password", "auth")), SNI: node.TLS.SNI}
		node.ShadowTLS.Version, err = linkInt(query, "version", 3)
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("%s: %w", protocol, err)
	}
	return node, nil
}

// vless://uuid@host:port?...#remark
func vlessLink(node *domain.Node, parsedURL *url.URL, query url.Values) error {
	node.Auth.UUID = parsedURL.User.Username()
	node.Auth.Flow = query.Get("flow")
	node.Transport = transport(query)
	node.PacketEncoding = param(query, "packetEncoding", "packet_encoding", "packet-encoding")
	publicKey := param(query, "pbk", "publicKey", "public_key", "pubkey")
	security := strings.ToLower(query.Get("security"))
	if security == "" {
		switch {
		case publicKey != "":
			security = "reality"
		case truthy(query.Get("tls")) || query.Get("sni") != "":
			security = "tls"
		}
	}
	switch security {
	case "reality":
		node.Reality = &domain.Reality{PublicKey: publicKey, ShortID: param(query, "sid", "shortId", "short_id")}
		node.TLS = tls(query, node.Server)
	case "tls", "xtls":
		node.TLS = tls(query, node.Server)
	case "", "none":
	default:
		return errors.New("unsupported security")
	}
	return nil
}

func linkInt(query url.Values, field string, fallback int) (int, error) {
	value, err := strconv.Atoi(cmp.Or(strings.TrimSpace(query.Get(field)), "0"))
	if err != nil {
		return 0, fmt.Errorf("invalid %s", field)
	}
	return cmp.Or(value, fallback), nil
}

func hysteriaObfs(kind, password string) string {
	switch strings.ToLower(kind) {
	case "none":
		return ""
	case "xplus":
		return password
	default:
		return cmp.Or(password, kind)
	}
}

func hysteria2Obfs(kind, password string) (string, string) {
	if strings.EqualFold(kind, "none") {
		return "", ""
	}
	if kind == "" && password != "" {
		kind = "salamander"
	}
	return kind, password
}
