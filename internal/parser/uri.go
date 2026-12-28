package parser

import (
	"cmp"
	"errors"
	"fmt"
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
	var host string
	var port int
	https := parsedURL.Scheme == "https"
	if protocol == domain.HTTP {
		host, port = parsedURL.Hostname(), 80
		if https {
			port = 443
		}
		if value := parsedURL.Port(); value != "" {
			port, err = strconv.Atoi(value)
		}
	} else {
		host, port, err = hostPort(parsedURL.Host)
	}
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
		// vless://uuid@host:port?...#remark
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
			fallthrough
		case "tls", "xtls":
			node.TLS = tls(query, host)
		case "", "none":
		default:
			return domain.Node{}, fmt.Errorf("%s: unsupported security", protocol)
		}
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
		for _, bandwidth := range []struct {
			field string
			value *int
		}{{"upmbps", &node.UpMbps}, {"downmbps", &node.DownMbps}} {
			if value := strings.TrimSpace(query.Get(bandwidth.field)); value != "" {
				*bandwidth.value, err = strconv.Atoi(value)
				if err != nil {
					return domain.Node{}, fmt.Errorf("%s: invalid %s", protocol, bandwidth.field)
				}
			}
			*bandwidth.value = cmp.Or(*bandwidth.value, 100)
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
		if protocol == domain.HTTP && (https || truthy(query.Get("tls")) || strings.EqualFold(query.Get("security"), "tls")) {
			node.TLS = tls(query, host)
		}
	case domain.TUIC:
		// tuic v5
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
		// shadowtls://password@host:port?version=3&sni=example.com#remark
		var version int
		if value := strings.TrimSpace(query.Get("version")); value != "" {
			version, err = strconv.Atoi(value)
			if err != nil {
				return domain.Node{}, errors.New("shadowtls: invalid version")
			}
		}
		node.TLS = tls(query, cmp.Or(query.Get("host"), host))
		node.ShadowTLS = &domain.ShadowTLS{
			Version:  cmp.Or(version, 3),
			Password: cmp.Or(password(parsedURL), param(query, "password", "auth")),
			SNI:      node.TLS.SNI,
		}
	}
	return node, nil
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
