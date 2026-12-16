package parser

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/luynrs/justray/internal/domain"
)

func decode(encoded string) ([]byte, error) {
	if strings.Contains(encoded, "%") {
		if unescaped, err := url.PathUnescape(encoded); err == nil {
			encoded = unescaped
		}
	}
	encoded = strings.TrimPrefix(strings.Join(strings.Fields(encoded), ""), "\ufeff")
	encoded = strings.TrimRight(encoded, "=")
	if decoded, err := base64.RawURLEncoding.DecodeString(encoded); err == nil {
		return decoded, nil
	}
	return base64.RawStdEncoding.DecodeString(encoded)
}

func hostPort(address string) (string, int, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, errors.New("invalid host or port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return "", 0, errors.New("invalid port")
	}
	return host, port, nil
}

func credentials(blob string) (method, password string) {
	if !strings.Contains(blob, ":") {
		if decoded, err := decode(blob); err == nil && strings.Contains(string(decoded), ":") {
			blob = string(decoded)
		}
	}
	method, password, _ = strings.Cut(blob, ":")
	return method, password
}

func password(parsedURL *url.URL) string {
	if password, found := parsedURL.User.Password(); found {
		return password
	}
	return parsedURL.User.Username()
}

func normalize(list []string) []string {
	var out []string
	for _, a := range list {
		if a == "" {
			continue
		}
		if !strings.Contains(a, "/") {
			if strings.Contains(a, ":") {
				a += "/128"
			} else {
				a += "/32"
			}
		}
		out = append(out, a)
	}
	return out
}

func transport(q url.Values) domain.Transport {
	network := strings.ToLower(cmp.Or(q.Get("type"), q.Get("net"), q.Get("network"), "tcp"))
	if network == "h2" {
		network = "http"
	}
	svc := cmp.Or(q.Get("serviceName"), q.Get("service_name"))
	if network == "grpc" && svc == "" {
		svc = strings.TrimPrefix(q.Get("path"), "/")
	}
	t := domain.Transport{
		Network:     network,
		Path:        q.Get("path"),
		Host:        cmp.Or(q.Get("host"), q.Get("sni")),
		ServiceName: svc,
		Mode:        cmp.Or(q.Get("mode"), q.Get("headerType")),
	}
	if network == "httpupgrade" {
		t.Path = upgradePath(t.Path)
	}
	if network == "xhttp" || network == "splithttp" {
		t.Network, t.Host, t.Mode, t.Extra = "xhttp", q.Get("host"), q.Get("mode"), q.Get("extra")
		if t.Mode == "" {
			switch headerType := q.Get("headerType"); headerType {
			case "auto", "packet-up", "stream-up", "stream-one":
				t.Mode = headerType
			}
		}
	}
	return t
}

func upgradePath(path string) string {
	if parsed, err := url.Parse(path); err == nil {
		if query := parsed.Query(); query.Get("ed") != "" {
			query.Del("ed")
			parsed.RawQuery = query.Encode()
		}
		return parsed.String()
	}
	return (&url.URL{Path: path}).EscapedPath()
}

func hostHeader[V any](headers map[string]V) V {
	if host, ok := headers["Host"]; ok {
		return host
	}
	for name, host := range headers {
		if strings.EqualFold(name, "Host") {
			return host
		}
	}
	var zero V
	return zero
}

func httpUpgrade(path, host string, headers map[string]string) domain.Transport {
	transport := domain.Transport{Network: "httpupgrade", Path: upgradePath(path), Host: cmp.Or(host, hostHeader(headers))}
	headers = maps.Clone(headers)
	maps.DeleteFunc(headers, func(name, _ string) bool { return strings.EqualFold(name, "Host") })
	if len(headers) > 0 {
		data, _ := json.Marshal(map[string]any{"headers": headers})
		transport.Extra = string(data)
	}
	return transport
}

func split(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// covers insecure=1, allowInsecure=true and friends
func truthy(s string) bool {
	v, _ := strconv.ParseBool(strings.TrimSpace(s))
	return v || strings.EqualFold(strings.TrimSpace(s), "yes")
}

func insecureTLS(q url.Values) bool {
	return truthy(q.Get("allowInsecure")) || truthy(q.Get("insecure")) || truthy(q.Get("allow_insecure")) ||
		truthy(q.Get("skip-cert-verify")) || truthy(q.Get("skip_cert_verify")) || truthy(q.Get("skipCertVerify"))
}

func addresses(v4, v6 string) []string {
	return normalize(append(split(v4), split(v6)...))
}

func fingerprint(fp string, insecure bool) (string, bool) {
	if isCertFingerprint(fp) {
		return "", true
	}
	return fp, insecure
}

// TLS block built from link query parameters
func tls(q url.Values, host string) *domain.TLS {
	fp, insecure := fingerprint(cmp.Or(q.Get("fp"), q.Get("fingerprint")), insecureTLS(q) || cmp.Or(q.Get("pinSHA256"), q.Get("pinsha256")) != "")
	return &domain.TLS{
		SNI:         cmp.Or(q.Get("sni"), q.Get("peer"), q.Get("server_name"), q.Get("serverName"), host),
		ALPN:        split(q.Get("alpn")),
		Fingerprint: cmp.Or(q.Get("client-fingerprint"), q.Get("clientFingerprint"), fp),
		Insecure:    insecure,
	}
}

func isCertFingerprint(s string) bool {
	clean := strings.ReplaceAll(s, ":", "")
	if len(clean) != 64 && len(clean) != 40 {
		return false
	}
	_, err := hex.DecodeString(clean)
	return err == nil
}

type stringOrSlice []string

func (s *stringOrSlice) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		return json.Unmarshal(b, (*[]string)(s))
	}
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return err
	}
	if str != "" {
		*s = []string{str}
	}
	return nil
}

type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	*f = flexInt(n)
	return nil
}

type flexString string

func (value *flexString) UnmarshalJSON(data []byte) error {
	var text stringOrSlice
	if err := json.Unmarshal(data, &text); err == nil {
		*value = flexString(strings.Join(text, ","))
		return nil
	}
	var boolean bool
	if err := json.Unmarshal(data, &boolean); err == nil {
		*value = flexString(strconv.FormatBool(boolean))
		return nil
	}
	return errors.New("invalid value: expected string, boolean or string array")
}
