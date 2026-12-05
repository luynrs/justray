package subscription

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/parser"
)

func (s *Service) Refresh(ctx context.Context, sub store.Subscription) (store.Subscription, error) {
	if sub.URL == "" {
		return sub, errors.New("missing subscription URL or share link")
	}
	if parser.IsLink(sub.URL) {
		node, err := parser.ParseURI(sub.URL)
		if err != nil {
			return sub, err
		}
		sub.Nodes, sub.Name, sub.Traffic = []domain.Node{node}, node.Name, domain.Traffic{}
		sub.UpdatedAt = time.Now().UTC()
		return sub, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.URL, nil)
	if err != nil || req.URL.Host == "" || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return sub, errors.New("invalid subscription URL or share link")
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return sub, ctx.Err()
	}
	req.Header = s.device.Clone()
	if hwid := s.device.Get("X-Hwid"); hwid != "" {
		req.Header.Set("X-Hwid", hash(hwid+req.URL.Hostname()))
	}

	client := http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" && r.URL.Scheme != "http" {
				return errors.New("invalid subscription redirect: HTTP or HTTPS required")
			}
			if via[len(via)-1].URL.Scheme == "https" && r.URL.Scheme == "http" {
				return errors.New("insecure redirect from HTTPS to HTTP")
			}
			if len(via) >= 10 {
				return errors.New("too many subscription redirects: 10")
			}
			// net/http copies headers from the original request on every hop.
			if r.URL.Host != via[0].URL.Host {
				for k := range s.device {
					r.Header.Del(k)
				}
				if hwid := s.device.Get("X-Hwid"); hwid != "" {
					r.Header.Set("X-Hwid", hash(hwid+r.URL.Hostname()))
				}
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
		return sub, fmt.Errorf("fetch subscription: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode != http.StatusOK:
		return sub, fmt.Errorf("HTTP %d", resp.StatusCode)
	case resp.Header.Get("X-Hwid-Max-Devices-Reached") == "true":
		return sub, errors.New("device limit reached")
	case resp.Header.Get("X-Hwid-Not-Supported") == "true":
		return sub, errors.New("device identification missing")
	}

	const maxBody = 10 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return sub, err
	}
	if len(body) > maxBody {
		return sub, errors.New("subscription response exceeds 10MB limit")
	}
	nodes, warning, err := parser.ParseSubscription(body)
	if err != nil {
		return sub, err
	}
	sub.Nodes, sub.Traffic, sub.Warning = nodes, usage(resp.Header), warning
	sub.UpdatedAt = time.Now().UTC()
	sub.Name = cmp.Or(title(resp.Header), sub.Name, req.URL.Host)
	return sub, nil
}

// "Subscription-Userinfo: upload=N; download=N; total=N; expire=unixSeconds"
func usage(h http.Header) domain.Traffic {
	var t domain.Traffic
	for field := range strings.SplitSeq(h.Get("Subscription-Userinfo"), ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(field), "=")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || n < 0 {
			continue
		}
		switch strings.TrimSpace(key) {
		case "upload":
			t.UploadBytes = n
		case "download":
			t.DownloadBytes = n
		case "total":
			t.TotalBytes = n
		case "expire":
			if n > 0 { // 0 = never
				t.ExpiresAt = time.Unix(n, 0).UTC()
			}
		}
	}
	return t
}

func title(h http.Header) string {
	if t := h.Get("Profile-Title"); t != "" {
		if b64, ok := strings.CutPrefix(t, "base64:"); ok {
			b64 = strings.TrimRight(strings.TrimSpace(b64), "=")
			if decoded, err := base64.RawStdEncoding.DecodeString(b64); err == nil {
				return string(decoded)
			}
			if decoded, err := base64.RawURLEncoding.DecodeString(b64); err == nil {
				return string(decoded)
			}
		}
		return t
	}
	if cd := h.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			return params["filename"]
		}
	}
	return ""
}
