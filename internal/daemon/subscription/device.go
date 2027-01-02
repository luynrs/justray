package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"

	"github.com/luynrs/justray/internal/platform/device"
)

func headers(ctx context.Context) (http.Header, error) {
	h := http.Header{}
	hwid, ver, model := device.Info(ctx)
	h.Set("User-Agent", device.UserAgent())
	h.Set("X-Device-OS", device.OSName())
	if ver != "" {
		h.Set("X-Ver-OS", ver)
	}
	if model != "" {
		h.Set("X-Device-Model", model)
	}

	if hwid == "" {
		return h, fmt.Errorf("no hwid on %s", device.OSName())
	}
	h.Set("X-Hwid", hwid)
	return h, nil
}

func hash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:16])
}
