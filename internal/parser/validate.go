package parser

import (
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/sagernet/sing-quic/hysteria"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

func prepare(node *domain.Node) error {
	for _, value := range []string{
		node.Auth.UUID, node.Auth.Username, node.Auth.Password, node.Auth.Method, node.Auth.Flow,
		node.PacketEncoding, node.Obfs, node.ObfsPassword,
	} {
		if !utf8.ValidString(value) {
			return errors.New("non-UTF8 credentials are not supported")
		}
	}
	if node.ShadowTLS != nil && !utf8.ValidString(node.ShadowTLS.Password) {
		return errors.New("non-UTF8 credentials are not supported")
	}
	plain := node.Protocol == domain.SOCKS || node.Protocol == domain.SS && node.ShadowTLS == nil
	if plain && (node.TLS != nil || node.Reality != nil) {
		return fmt.Errorf("%s: TLS is not supported", node.Protocol)
	}
	if node.Reality != nil && node.Reality.PublicKey == "" {
		return errors.New("reality: missing public key")
	}
	if err := outbound.Validate(node); err != nil {
		return err
	}
	if node.Server == "" || !domain.ValidPort(node.Port) {
		return errors.New("missing host or valid port")
	}
	if node.Protocol == domain.HY1 || node.Protocol == domain.HY2 {
		if min(node.UpMbps, node.DownMbps) < 0 || max(node.UpMbps, node.DownMbps) > math.MaxInt/hysteria.MbpsToBps {
			return fmt.Errorf("%s: bandwidth out of range", node.Protocol)
		}
	}
	return nil
}
