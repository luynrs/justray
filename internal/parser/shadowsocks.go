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

func shadowsocks(uri string) (domain.Node, error) {
	_, rest, _ := strings.Cut(uri, "://")

	rest, remark, _ := strings.Cut(rest, "#")
	rest, query, hasQuery := strings.Cut(rest, "?")
	legacy := !strings.Contains(rest, "@")
	if legacy {
		if decoded, err := decode(rest); err == nil {
			rest = string(decoded)
			hostStart := -1
			for i, char := range rest {
				if char == '@' {
					hostStart = i + 1
				}
				if hostStart < 0 || char != '#' && char != '?' {
					continue
				}
				if _, _, err := hostPort(strings.TrimSuffix(rest[hostStart:i], "/")); err != nil {
					hostStart = -1
					continue
				}
				metadata, innerRemark, _ := strings.Cut(rest[i:], "#")
				_, innerQuery, _ := strings.Cut(metadata, "?")
				rest = rest[:i]
				remark = cmp.Or(remark, innerRemark)
				if !hasQuery {
					query = innerQuery
				}
				break
			}
		}
	}
	if unescaped, err := url.PathUnescape(remark); err == nil {
		remark = unescaped
	}
	pluginName := plugin(query)
	at := strings.LastIndexByte(rest, '@')
	if at < 0 {
		return domain.Node{}, errors.New("ss: missing host")
	}
	userinfo := rest[:at]
	if !legacy {
		if unescaped, err := url.PathUnescape(userinfo); err == nil {
			userinfo = unescaped
		}
	}
	method, password := credentials(userinfo)
	host, port, err := hostPort(strings.TrimSuffix(rest[at+1:], "/")) // SIP002 allows an empty path
	if err != nil {
		return domain.Node{}, fmt.Errorf("ss: %w", err)
	}

	n := domain.Node{
		Name:     cmp.Or(remark, host),
		Protocol: domain.SS,
		Server:   host,
		Port:     port,
		Auth:     domain.Auth{Method: method, Password: password},
	}
	if pluginName != "" {
		stls, err := shadowTLS(pluginName, host)
		if err != nil {
			return domain.Node{}, fmt.Errorf("ss: %w", err)
		}
		n.ShadowTLS = stls
	}
	return n, nil
}

func plugin(query string) string {
	qv, err := url.ParseQuery(query)
	if err == nil && qv.Get("plugin") != "" {
		return qv.Get("plugin")
	}
	for pair := range strings.SplitSeq(query, "&") {
		if k, v, ok := strings.Cut(pair, "="); ok && k == "plugin" {
			if unescaped, err := url.QueryUnescape(v); err == nil {
				return unescaped
			}
			return v
		}
	}
	return ""
}

func shadowTLS(raw, host string) (*domain.ShadowTLS, error) {
	base, options, _ := strings.Cut(raw, ";")
	if base != "shadow-tls" {
		return nil, fmt.Errorf("unsupported plugin: %s", base)
	}
	stls := &domain.ShadowTLS{Version: 3, SNI: host}
	for option := range strings.SplitSeq(options, ";") {
		key, value, ok := strings.Cut(option, "=")
		if !ok {
			continue
		}
		switch key {
		case "host", "sni":
			stls.SNI = value
		case "password":
			stls.Password = value
		case "version":
			version, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || version < 0 || version > 3 {
				return nil, errors.New("shadowtls: invalid version")
			}
			stls.Version = cmp.Or(version, 3)
		}
	}
	if stls.Password == "" {
		return nil, errors.New("shadow-tls: missing password")
	}
	return stls, nil
}
