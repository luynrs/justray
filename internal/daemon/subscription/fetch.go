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

func (s *Service) Import(ctx context.Context, raw string) (store.Subscription, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return store.Subscription{}, errors.New("missing subscription URL or share link")
	}
	node, err := parser.ParseURI(raw)
	if err == parser.ErrNotLink {
		return s.Refresh(ctx, store.Subscription{URL: raw})
	}
	if err != nil {
		return store.Subscription{}, err
	}
	return store.Subscription{Nodes: []domain.Node{node}}, nil
}

func (s *Service) Refresh(ctx context.Context, sub store.Subscription) (store.Subscription, error) {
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
	setHWID := func(r *http.Request) {
		if hwid := s.device.Get("X-Hwid"); hwid != "" {
			r.Header.Set("X-Hwid", hash(hwid+strings.ToLower(r.URL.Hostname())))
		}
	}
	setHWID(req)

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
			if !strings.EqualFold(r.URL.Host, via[0].URL.Host) {
				for k := range s.device {
					r.Header.Del(k)
				}
				setHWID(r)
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return sub, cmp.Or(errors.Unwrap(err), err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode != http.StatusOK:
		return sub, fmt.Errorf("http status %d", resp.StatusCode)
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
	sub.Nodes, sub.Traffic, sub.Warning = nodes, parseTraffic(resp.Header), warning
	sub.UpdatedAt = time.Now().UTC()
	sub.Name = cmp.Or(profileTitle(resp.Header), sub.Name, req.URL.Host)
	return sub, nil
}

// "Subscription-Userinfo: upload=N; download=N; total=N; expire=unixSeconds"
func parseTraffic(h http.Header) domain.Traffic {
	var t domain.Traffic
	for field := range strings.SplitSeq(h.Get("Subscription-Userinfo"), ";") {
		key, value, _ := strings.Cut(field, "=")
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
			if n > 0 && n <= 253402300799 {
				t.ExpiresAt = time.Unix(n, 0).UTC()
			}
		}
	}
	return t
}

func profileTitle(h http.Header) string {
	if t := h.Get("Profile-Title"); t != "" {
		if b64, ok := strings.CutPrefix(t, "base64:"); ok {
			b64 = strings.TrimRight(strings.TrimSpace(b64), "=")
			for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
				if decoded, err := encoding.DecodeString(b64); err == nil {
					return string(decoded)
				}
			}
		}
		return t
	}
	_, params, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	return params["filename"]
}
