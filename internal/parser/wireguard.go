package parser

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sagernet/sing-box/option"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

// wireguard://private-key@host:port?publickey=...&address=10.0.0.2/32#remark
func wireguard(uri string) (domain.Node, error) {
	scheme, rest, _ := strings.Cut(uri, "://")
	if key, endpoint, ok := strings.Cut(rest, "@"); ok && !strings.ContainsAny(key, "?#") {
		uri = scheme + "://" + strings.ReplaceAll(key, "/", "%2F") + "@" + endpoint
	}
	u, err := url.Parse(uri)
	if err != nil {
		return domain.Node{}, err
	}
	host, port, err := hostPort(u.Host)
	if err != nil {
		return domain.Node{}, fmt.Errorf("wireguard: %w", err)
	}
	u.RawQuery = strings.ReplaceAll(u.RawQuery, ";", "%3B")
	query, err := url.ParseQuery(u.RawQuery)
	literal := query
	if err == nil && strings.Contains(u.RawQuery, "+") {
		literal, err = url.ParseQuery(strings.ReplaceAll(u.RawQuery, "+", "%2B"))
	}
	if err != nil {
		return domain.Node{}, errors.New("wireguard: invalid query")
	}
	var reserved []byte
	if value := param(literal, "reserved", "reserved_bytes", "reserved-bytes"); value != "" {
		reserved = parseReserved(value)
		if reserved == nil {
			return domain.Node{}, errors.New("wireguard: invalid reserved bytes")
		}
	}
	var mtu uint64
	if value := query.Get("mtu"); value != "" {
		mtu, err = strconv.ParseUint(value, 10, 32)
		if err != nil {
			return domain.Node{}, errors.New("wireguard: invalid mtu")
		}
	}
	fields := make(map[string]any)
	for name, values := range query {
		if strings.EqualFold(name, "ip") {
			continue
		}
		field := amneziaField(name)
		if field == "" {
			key := strings.ToLower(name)
			if strings.HasPrefix(key, "awg") || slices.Contains([]string{"j1", "j2", "j3", "itime"}, key) {
				return domain.Node{}, fmt.Errorf("amneziawg: unsupported parameter: %s", name)
			}
			continue
		}
		if _, exists := fields[field]; exists || len(values) != 1 {
			return domain.Node{}, fmt.Errorf("amneziawg: duplicate parameter: %s", field)
		}
		if field == "header_protection_key" {
			fields[field] = literal.Get(name)
		} else {
			fields[field] = values[0]
		}
	}
	awgOptions, err := amneziaWG(fields)
	if err != nil {
		return domain.Node{}, err
	}
	w := outbound.WireGuard{
		AmneziaWGOptions:            awgOptions,
		PrivateKey:                  cmp.Or(u.User.Username(), param(literal, "privatekey", "private_key", "private-key", "privkey")),
		PeerPublicKey:               param(literal, "publickey", "public_key", "public-key", "peer_public_key", "pubkey", "pbk"),
		PreSharedKey:                param(literal, "presharedkey", "preshared_key", "pre-shared-key", "psk"),
		Address:                     addresses(param(literal, "address", "addresses", "ip"), literal.Get("ipv6")),
		Reserved:                    reserved,
		MTU:                         uint32(mtu),
		PersistentKeepaliveInterval: option.AWGRange(param(literal, "persistent_keepalive_interval", "persistent-keepalive", "keepalive")),
	}
	return w.Node(domain.Node{Name: cmp.Or(u.Fragment, host), Server: host, Port: port})
}

func parseReserved(s string) []uint8 {
	s = strings.Trim(s, "[]")
	if parts := strings.Split(s, ","); len(parts) == 3 {
		result := make([]uint8, 3)
		for i, p := range parts {
			n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 8)
			if err != nil {
				return nil
			}
			result[i] = uint8(n)
		}
		return result
	}
	if b, err := decode(s); err == nil && len(b) == 3 {
		return b
	}
	return nil
}
