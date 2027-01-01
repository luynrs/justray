package outbound

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/v2rayxhttp"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/luynrs/justray/internal/domain"
)

func Validate(node *domain.Node) error {
	_, err := build(node, Tag, true)
	return err
}

var errInsecureTLS = errors.New("insecure TLS is not supported")

const maxDatagramSize = 65507

func validateResolver(options any) error {
	wrapper, ok := options.(option.DialerOptionsWrapper)
	if !ok {
		return nil
	}
	if resolver := wrapper.TakeDialerOptions().DomainResolver; resolver != nil && resolver.Server != "" {
		return errors.New("unsupported native domain_resolver reference")
	}
	return nil
}

func validateAuth(protocol domain.Proto, auth domain.Auth, shadow *domain.ShadowTLS) error {
	switch protocol {
	case domain.VLESS, domain.VMess, domain.TUIC:
		if auth.UUID == "" {
			return fmt.Errorf("%s: missing uuid", protocol)
		}
	case domain.Trojan, domain.HY2, domain.AnyTLS:
		if auth.Password == "" {
			return fmt.Errorf("%s: missing password", protocol)
		}
	case domain.HY1:
		if auth.Password == "" {
			return fmt.Errorf("%s: missing auth", protocol)
		}
	case domain.SS:
		if auth.Method == "" || auth.Password == "" {
			return fmt.Errorf("%s: missing method or password", protocol)
		}
	case domain.Shadow:
		if shadow == nil {
			return fmt.Errorf("%s: missing settings", protocol)
		}
	case domain.SOCKS, domain.HTTP, domain.WG:
	default:
		return fmt.Errorf("unsupported protocol: %s", protocol)
	}
	if shadow != nil {
		if shadow.Version < 0 || shadow.Version > 3 {
			return errors.New("shadowtls: invalid version")
		}
		if shadow.Password == "" {
			return errors.New("shadowtls: missing password")
		}
	}
	return nil
}

func validateTransport(options *option.V2RayTransportOptions, importing bool) error {
	if options == nil || options.Type != C.V2RayTransportTypeXHTTP {
		return nil
	}
	for _, raw := range []string{options.XHTTPOptions.XPaddingBytes, options.XHTTPOptions.SessionLength} {
		for part := range strings.SplitSeq(raw, "-") {
			if size, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && size > http.DefaultMaxHeaderBytes {
				return errors.New("xhttp: metadata exceeds size limit")
			}
		}
	}
	if !importing {
		return nil
	}
	client, err := v2rayxhttp.NewClient(context.Background(), nil, M.Socksaddr{}, options.XHTTPOptions, nil)
	if err != nil {
		return fmt.Errorf("xhttp: %w", err)
	}
	return client.Close()
}

func validateWireGuard(settings *option.WireGuardEndpointOptions) error {
	if settings.PrivateKey == "" || len(settings.Address) == 0 || len(settings.Peers) == 0 {
		return errors.New("wireguard: missing private key, address or peer")
	}
	for _, peer := range settings.Peers {
		if peer.PublicKey == "" {
			return errors.New("wireguard: missing peer public key")
		}
		if len(peer.Reserved) != 0 && len(peer.Reserved) != 3 {
			return errors.New("wireguard: reserved must be three bytes")
		}
		if _, err := peer.PersistentKeepaliveInterval.SpecMax(math.MaxUint16); err != nil {
			return fmt.Errorf("wireguard: persistent_keepalive_interval: %w", err)
		}
	}
	junkBytes := uint64(settings.Jc) * (uint64(settings.Jmax) + 8)
	if settings.Jc > math.MaxUint16 || max(settings.Jmin, settings.Jmax) > maxDatagramSize || junkBytes > 8<<20 {
		return errors.New("amneziawg: junk count or packet size exceeds allocation limits")
	}
	for _, packet := range []string{settings.I1, settings.I2, settings.I3, settings.I4, settings.I5} {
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
	}
	return nil
}
