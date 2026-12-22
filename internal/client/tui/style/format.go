package style

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func ErrorText(err error) string {
	if err == nil || ipc.ErrorType(err) == "canceled" {
		return ""
	}
	if msg := err.Error(); msg != "" {
		return "Error: " + msg
	}
	return ""
}

func Clip(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(s)
}

func Pad(text string, width int) string {
	return text + strings.Repeat(" ", max(0, width-lipgloss.Width(text)))
}

// right-align the second field, minimum gap of two spaces
func Flush(left, right string, width int) string {
	if right == "" {
		return left
	}
	leftWidth := lipgloss.Width(left)
	gap := RightStart(width, leftWidth, lipgloss.Width(right)) - leftWidth
	return left + strings.Repeat(" ", gap) + right
}

func RightStart(width, left, right int) int { return max(width-right, left+2) }

func Fit(body string, n int) string {
	lines := strings.Split(body, "\n")
	for len(lines) < n {
		lines = append(lines, "")
	}
	return strings.Join(lines[:max(n, 0)], "\n")
}

func (t Terminal) Sanitize(s string, emoji bool) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		if !emoji || bool(t) {
			switch {
			case r >= 0x1f000 && r <= 0x1ffff,
				r >= 0x2600 && r <= 0x27bf,
				r >= 0x2b00 && r <= 0x2bff,
				r >= 0x2190 && r <= 0x21ff,
				r >= 0x2300 && r <= 0x23ff,
				r >= 0x25a0 && r <= 0x25ff,
				r == 0x203c, r == 0x2049, r == 0x2122, r == 0x2139,
				r == 0x24c2, r == 0x2934, r == 0x2935,
				r == 0x3030, r == 0x303d, r == 0x3297, r == 0x3299,
				r == 0xfe0f, r == 0x200d, r == 0x20e3:
				return -1
			}
		}
		return r
	}, s))
}

func Bytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func duration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func Since(t time.Time) string { return duration(max(0, time.Since(t))) + " ago" }

func Uptime(d time.Duration) string {
	d = max(0, d.Round(time.Second))
	days := int(d.Hours()) / 24
	h, m, s := int(d.Hours())%24, int(d.Minutes())%60, int(d.Seconds())%60

	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, h, m)
	}
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func Expiry(t time.Time) string {
	d := time.Until(t)
	if d < 0 {
		return "expired " + Since(t)
	}
	if d > math.MaxInt64/2 {
		return t.Format("2006-01-02")
	}
	return duration(d) + " left"
}

func (t Terminal) Usage(traffic domain.Traffic) string {
	used := traffic.UploadBytes + traffic.DownloadBytes
	var usage string
	switch {
	case traffic.TotalBytes > 0:
		usage = fmt.Sprintf("%s %s %s",
			Gray.Render(Bytes(used)),
			t.progress(float64(used)/float64(traffic.TotalBytes)),
			Gray.Render(Bytes(traffic.TotalBytes)))
	case used > 0:
		usage = Gray.Render(Bytes(used) + " used")
	default:
		usage = Gray.Render("No data")
	}
	if !traffic.ExpiresAt.IsZero() {
		usage += Gray.Render(" "+t.Sep()+" ") + Gray.Render(Expiry(traffic.ExpiresAt))
	}
	return usage
}
