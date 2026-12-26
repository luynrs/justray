package parser

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/luynrs/justray/internal/domain"
)

// v2rayn schema
type vmessLink struct {
	PS            string          `json:"ps"`
	Add           string          `json:"add"`
	Port          flexInt         `json:"port"`
	ID            string          `json:"id"`
	AID           flexInt         `json:"aid"`
	SCY           string          `json:"scy"`
	Net           string          `json:"net"`
	Type          string          `json:"type"`
	Mode          string          `json:"mode"`
	Host          string          `json:"host"`
	Path          string          `json:"path"`
	TLS           flexString      `json:"tls"`
	SNI           string          `json:"sni"`
	ALPN          flexString      `json:"alpn"`
	FP            string          `json:"fp"`
	Insecure      flexString      `json:"insecure"`
	AllowInsecure flexString      `json:"allowInsecure"`
	Extra         json.RawMessage `json:"extra"`
}

// vmess://<base64 json>
func vmess(uri string) (domain.Node, error) {
	_, payload, _ := strings.Cut(uri, "://")
	payload, frag, _ := strings.Cut(payload, "#")
	if u, err := url.PathUnescape(frag); err == nil {
		frag = u
	}

	data, err := decode(payload)
	if err != nil {
		return domain.Node{}, errors.New("vmess: invalid base64")
	}
	var vm vmessLink
	if err := json.Unmarshal(data, &vm); err != nil {
		return domain.Node{}, errors.New("vmess: invalid JSON")
	}
	network := strings.ToLower(cmp.Or(vm.Net, "tcp"))
	if network == "h2" {
		network = "http"
	}
	host, _, _ := strings.Cut(vm.Host, ",")
	host = strings.TrimSpace(host)
	n := domain.Node{
		Name:     cmp.Or(vm.PS, frag, vm.Add),
		Protocol: domain.VMess,
		Server:   vm.Add,
		Port:     int(vm.Port),
		Auth: domain.Auth{
			UUID:    vm.ID,
			AlterID: int(vm.AID),
			Method:  strings.ToLower(cmp.Or(vm.SCY, "auto")),
		},
		Transport: domain.Transport{
			Network: network,
			Path:    vm.Path,
			Host:    cmp.Or(host, vm.SNI),
			Mode:    vm.Type,
		},
	}
	if network == "grpc" {
		n.Transport.ServiceName = vm.Path // grpc exports reuse "path" as name
	}
	if network == "httpupgrade" {
		n.Transport.Path = upgradePath(n.Transport.Path)
	}
	if network == "xhttp" || network == "splithttp" {
		n.Transport.Network, n.Transport.Host, n.Transport.Mode = "xhttp", host, vm.Mode
		if n.Transport.Mode == "" && vm.Type != "none" {
			n.Transport.Mode = vm.Type
		}
		if len(vm.Extra) > 0 && vm.Extra[0] == '"' {
			_ = json.Unmarshal(vm.Extra, &n.Transport.Extra)
		} else {
			n.Transport.Extra = string(vm.Extra)
		}
	}
	tlsStr := strings.ToLower(string(vm.TLS))
	if tlsStr == "tls" || tlsStr == "reality" || tlsStr == "xtls" || truthy(tlsStr) {
		fp, insecure := fingerprint(vm.FP, truthy(string(vm.Insecure)) || truthy(string(vm.AllowInsecure)))
		n.TLS = &domain.TLS{
			SNI:         cmp.Or(vm.SNI, host, vm.Add),
			ALPN:        split(string(vm.ALPN)),
			Fingerprint: fp,
			Insecure:    insecure,
		}
	}
	return n, nil
}
