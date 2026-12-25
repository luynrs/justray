package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/luynrs/justray/internal/platform/device"
	"github.com/luynrs/justray/internal/version"
)

func headers(ctx context.Context) (http.Header, error) {
	h := http.Header{}
	osName, hwid, ver, model := device.Info(ctx)
	h.Set("User-Agent", "justray/"+version.Version+"/"+strings.ToLower(osName))
	h.Set("X-Device-OS", osName)
	if ver != "" {
		h.Set("X-Ver-OS", ver)
	}
	if model != "" {
		h.Set("X-Device-Model", model)
	}

	if hwid == "" {
		return h, fmt.Errorf("no hwid on %s", osName)
	}
	h.Set("X-Hwid", hash(hwid))
	return h, nil
}

func hash(raw string) string {
	sum := sha256.Sum256([]byte("justray:" + raw))
	return hex.EncodeToString(sum[:16])
}
