package parser

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-quic/hysteria"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

func validate(node domain.Node) error {
	auth := node.Auth
	var shadowPassword string
	if node.ShadowTLS != nil {
		shadowPassword = node.ShadowTLS.Password
	}
	for _, value := range []string{
		auth.UUID, auth.Username, auth.Password, auth.Method, auth.Flow,
		node.PacketEncoding, node.Obfs, node.ObfsPassword, shadowPassword,
	} {
		if !utf8.ValidString(value) {
			return errors.New("non-UTF8 credentials are not supported")
		}
	}
	plain := node.Protocol == domain.SOCKS || node.Protocol == domain.SS && node.ShadowTLS == nil
	if plain && (node.TLS != nil || node.Reality != nil) {
		return fmt.Errorf("%s: TLS is not supported", node.Protocol)
	}
	if node.Reality != nil && node.Reality.PublicKey == "" {
		return errors.New("reality: missing public key")
	}
	if node.Server == "" || !domain.ValidPort(node.Port) {
		return errors.New("missing host or valid port")
	}
	if node.Protocol == domain.HY1 || node.Protocol == domain.HY2 {
		if min(node.UpMbps, node.DownMbps) < 0 || max(node.UpMbps, node.DownMbps) > math.MaxInt/hysteria.MbpsToBps {
			return fmt.Errorf("%s: bandwidth out of range", node.Protocol)
		}
	}
	endpoint, _, err := outbound.New(node, "node")
	if err != nil || endpoint == nil {
		return err
	}
	wg := endpoint.Options.(*option.WireGuardEndpointOptions)
	junkBytes := uint64(wg.Jc) * (uint64(wg.Jmax) + 8)
	if wg.Jc > math.MaxUint16 || max(wg.Jmin, wg.Jmax) > maxDatagramSize || junkBytes > 8<<20 {
		return errors.New("amneziawg: junk count or packet size exceeds allocation limits")
	}
	for _, packet := range []string{wg.I1, wg.I2, wg.I3, wg.I4, wg.I5} {
		if err := validatePacket(packet); err != nil {
			return err
		}
	}
	return nil
}

const maxDatagramSize = 65507

func validatePacket(packet string) error {
	if strings.ContainsAny(packet, "\r\n") {
		return errors.New("amneziawg: packet templates must not contain line breaks")
	}
	size := 0
	for {
		_, remaining, found := strings.Cut(packet, "<")
		if !found {
			break
		}
		tag, remaining, found := strings.Cut(remaining, ">")
		if !found {
			break
		}
		packet = remaining
		parts := strings.Fields(tag)
		if len(parts) == 0 {
			continue
		}
		switch parts[0] {
		case "t":
			size += 4
		case "b":
			if len(parts) > 1 {
				size += len(strings.TrimPrefix(parts[1], "0x")) / 2
			}
		case "r", "rc", "rd", "dz":
			if len(parts) > 1 {
				length, err := strconv.Atoi(parts[1])
				if err != nil || length < 0 || length > maxDatagramSize-size {
					return errors.New("amneziawg: packet template exceeds UDP payload limit")
				}
				size += length
			}
		}
		if size > maxDatagramSize {
			return errors.New("amneziawg: packet template exceeds UDP payload limit")
		}
	}
	return nil
}
