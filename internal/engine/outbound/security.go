package outbound

import (
	"cmp"

	"github.com/sagernet/sing-box/option"

	"github.com/luynrs/justray/internal/domain"
)

func requiresTLS(protocol domain.Proto) bool {
	switch protocol {
	case domain.HY1, domain.HY2, domain.TUIC, domain.AnyTLS, domain.Shadow:
		return true
	}
	return false
}

func tlsOptions(n domain.Node) *option.OutboundTLSOptions {
	if n.TLS == nil && n.Reality == nil {
		if n.ShadowTLS != nil {
			return &option.OutboundTLSOptions{Enabled: true, ServerName: cmp.Or(n.ShadowTLS.SNI, n.Server)}
		}
		if !requiresTLS(n.Protocol) {
			return nil
		}
	}
	tls := &option.OutboundTLSOptions{Enabled: true, ServerName: n.Server}
	if n.Reality != nil {
		tls.Reality = &option.OutboundRealityOptions{
			Enabled:   true,
			PublicKey: n.Reality.PublicKey,
			ShortID:   n.Reality.ShortID,
		}
		tls.UTLS = &option.OutboundUTLSOptions{Enabled: true, Fingerprint: "chrome"}
	}
	if n.TLS != nil {
		tls.ServerName = cmp.Or(n.TLS.SNI, n.Server)
		tls.Insecure = n.TLS.Insecure
		tls.ALPN = n.TLS.ALPN
		if n.TLS.Fingerprint != "" {
			tls.UTLS = &option.OutboundUTLSOptions{Enabled: true, Fingerprint: n.TLS.Fingerprint}
		}
	}
	return tls
}
