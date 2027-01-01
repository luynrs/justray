package parser

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/luynrs/justray/internal/domain"
)

type parseResult struct {
	nodes   []domain.Node
	skipped map[string]int
}

func (r *parseResult) add(node domain.Node, err error) {
	if err == nil {
		err = prepare(&node)
	}
	if err == nil {
		r.nodes = append(r.nodes, node)
		return
	}
	reason := err.Error()
	if errors.Is(err, errUnsupported) {
		reason = "unsupported"
	}
	if r.skipped == nil {
		r.skipped = make(map[string]int)
	}
	r.skipped[reason]++
}

func (r *parseResult) finish() ([]domain.Node, string, error) {
	var reasons []string
	var total int
	for reason, count := range r.skipped {
		total += count
		reasons = append(reasons, fmt.Sprintf("%s: %d", reason, count))
	}
	slices.Sort(reasons)
	var warning string
	if total > 0 {
		warning = fmt.Sprintf("skipped nodes: %d (%s)", total, strings.Join(reasons, "; "))
	}
	if len(r.nodes) == 0 {
		if warning != "" {
			return nil, "", fmt.Errorf("no supported nodes; %s", warning)
		}
		return nil, "", errors.New("no supported nodes in subscription")
	}
	return r.nodes, warning, nil
}

func ParseSubscription(raw []byte) ([]domain.Node, string, error) {
	body := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(raw), []byte("\xef\xbb\xbf")))
	if !bytes.ContainsAny(body, ":{}[]") {
		if decoded, err := decode(string(body)); err == nil {
			body = bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(decoded), []byte("\xef\xbb\xbf")))
		}
	}
	var r parseResult
	jsonLike := len(body) > 0 && (body[0] == '{' || body[0] == '[')
	if jsonLike && json.Valid(body) {
		if err := r.json(body); err != nil {
			return nil, "", err
		}
		return r.finish()
	}
	var document struct {
		Proxies []yaml.Node `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(body, &document); err == nil && document.Proxies != nil {
		r.clash(document.Proxies)
		return r.finish()
	} else if err != nil {
		for line := range strings.Lines(string(body)) {
			if strings.HasPrefix(strings.TrimSpace(line), "proxies:") {
				return nil, "", errors.New("clash: invalid YAML")
			}
		}
	}
	if jsonLike {
		return nil, "", errors.New("invalid JSON subscription")
	}
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || strings.HasPrefix(line, "//") {
			continue
		}
		node, err := parse(line)
		if err != ErrNotLink {
			r.add(node, err)
		}
	}
	return r.finish()
}

func (r *parseResult) json(body []byte) error {
	documents := []json.RawMessage{body}
	if body[0] == '[' {
		if err := json.Unmarshal(body, &documents); err != nil {
			return errors.New("invalid JSON subscription")
		}
	}
	var pending []json.RawMessage
	for _, raw := range documents {
		var document struct {
			Type      json.RawMessage `json:"type"`
			Protocol  json.RawMessage `json:"protocol"`
			Outbounds json.RawMessage `json:"outbounds"`
			Endpoints json.RawMessage `json:"endpoints"`
			Proxies   json.RawMessage `json:"proxies"`
			Remarks   json.RawMessage `json:"remarks"`
		}
		if json.Unmarshal(raw, &document) != nil || document.Type != nil || document.Protocol != nil ||
			document.Outbounds == nil && document.Endpoints == nil && document.Proxies == nil {
			pending = append(pending, raw)
			continue
		}
		if err := r.outbounds(pending, nil); err != nil {
			return err
		}
		pending = nil
		var entries []json.RawMessage
		for _, list := range []json.RawMessage{document.Outbounds, document.Endpoints} {
			if list == nil {
				continue
			}
			var outbounds []json.RawMessage
			if json.Unmarshal(list, &outbounds) != nil {
				return errors.New("invalid JSON outbound list")
			}
			entries = append(entries, outbounds...)
		}
		if err := r.outbounds(entries, document.Remarks); err != nil {
			return err
		}
		if document.Proxies != nil {
			var proxies []yaml.Node
			if yaml.Unmarshal(document.Proxies, &proxies) != nil {
				return errors.New("clash: invalid proxy list")
			}
			r.clash(proxies)
		}
	}
	return r.outbounds(pending, nil)
}

type singboxOutbound struct {
	Type   string `json:"type"`
	Tag    string `json:"tag"`
	Detour string `json:"detour"`
	raw    json.RawMessage
}

type jsonOutbound struct {
	singbox *singboxOutbound
	xray    *xrayOutbound
}

func decodeOutbound(raw json.RawMessage) (jsonOutbound, error) {
	var kind struct {
		Type     json.RawMessage `json:"type"`
		Protocol json.RawMessage `json:"protocol"`
	}
	if json.Unmarshal(raw, &kind) != nil || kind.Type == nil && kind.Protocol == nil {
		return jsonOutbound{}, errors.New("invalid outbound fields")
	}
	if kind.Type != nil {
		outbound := singboxOutbound{raw: raw}
		if json.Unmarshal(raw, &outbound) != nil || outbound.Type == "" {
			return jsonOutbound{}, errors.New("sing-box: invalid outbound fields")
		}
		switch strings.ToLower(outbound.Type) {
		case "direct", "block", "dns", "selector", "urltest":
			return jsonOutbound{}, nil
		case "vless", "vmess", "trojan", "shadowsocks", "shadowtls", "hysteria", "hysteria2", "tuic", "anytls", "socks", "http", "wireguard":
			return jsonOutbound{singbox: &outbound}, nil
		}
		return jsonOutbound{}, errUnsupported
	}
	var outbound xrayOutbound
	if json.Unmarshal(raw, &outbound) != nil || outbound.Protocol == "" {
		return jsonOutbound{}, errors.New("xray: invalid outbound fields")
	}
	switch strings.ToLower(outbound.Protocol) {
	case "freedom", "blackhole", "dns", "loopback":
		return jsonOutbound{}, nil
	case "vless", "vmess", "trojan", "shadowsocks", "ss":
		return jsonOutbound{xray: &outbound}, nil
	}
	return jsonOutbound{}, errUnsupported
}

func (r *parseResult) outbounds(entries []json.RawMessage, remarks json.RawMessage) error {
	outbounds := make([]jsonOutbound, 0, len(entries))
	shadowTLS := make(map[string]json.RawMessage)
	detoured := make(map[string]bool)
	xrayCount := 0
	for _, raw := range entries {
		outbound, err := decodeOutbound(raw)
		if err != nil {
			r.add(domain.Node{}, err)
			continue
		}
		if outbound.xray != nil {
			xrayCount++
		}
		if singbox := outbound.singbox; singbox != nil {
			if strings.EqualFold(singbox.Type, "shadowtls") && singbox.Tag != "" {
				shadowTLS[singbox.Tag] = raw
			}
			if strings.EqualFold(singbox.Type, "shadowsocks") && singbox.Detour != "" {
				detoured[singbox.Detour] = true
			}
		}
		outbounds = append(outbounds, outbound)
	}
	var name string
	if xrayCount > 0 && len(remarks) > 0 && json.Unmarshal(remarks, &name) != nil {
		return errors.New("xray: invalid remarks")
	}
	for _, outbound := range outbounds {
		if outbound.xray != nil {
			r.xray(*outbound.xray, name, xrayCount)
			continue
		}
		singbox := outbound.singbox
		if singbox == nil || strings.EqualFold(singbox.Type, "shadowtls") && detoured[singbox.Tag] {
			continue
		}
		node := domain.Node{Name: singbox.Tag, Protocol: domain.Proto(strings.ToLower(singbox.Type)), Native: []json.RawMessage{singbox.raw}}
		if companion := shadowTLS[singbox.Detour]; companion != nil {
			node.Native = append(node.Native, companion)
		}
		r.add(node, nil)
	}
	return nil
}
