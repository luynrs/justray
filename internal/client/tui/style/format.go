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
	if err == nil || err.Error() == "" || ipc.ErrorType(err) == "canceled" {
		return ""
	}
	return "Error: " + err.Error()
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
	n = max(n, 0)
	lines := strings.Split(body+strings.Repeat("\n", n), "\n")
	return strings.Join(lines[:n], "\n")
}

var emojis = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x200d, Hi: 0x200d, Stride: 1},
		{Lo: 0x203c, Hi: 0x203c, Stride: 1},
		{Lo: 0x2049, Hi: 0x2049, Stride: 1},
		{Lo: 0x20e3, Hi: 0x20e3, Stride: 1},
		{Lo: 0x2122, Hi: 0x2122, Stride: 1},
		{Lo: 0x2139, Hi: 0x2139, Stride: 1},
		{Lo: 0x2190, Hi: 0x21ff, Stride: 1},
		{Lo: 0x2300, Hi: 0x23ff, Stride: 1},
		{Lo: 0x24c2, Hi: 0x24c2, Stride: 1},
		{Lo: 0x25a0, Hi: 0x25ff, Stride: 1},
		{Lo: 0x2600, Hi: 0x27bf, Stride: 1},
		{Lo: 0x2934, Hi: 0x2935, Stride: 1},
		{Lo: 0x2b00, Hi: 0x2bff, Stride: 1},
		{Lo: 0x3030, Hi: 0x3030, Stride: 1},
		{Lo: 0x303d, Hi: 0x303d, Stride: 1},
		{Lo: 0x3297, Hi: 0x3299, Stride: 2},
		{Lo: 0xfe0f, Hi: 0xfe0f, Stride: 1},
	},
	R32: []unicode.Range32{{Lo: 0x1f000, Hi: 0x1ffff, Stride: 1}},
}

func (t Terminal) Sanitize(s string, emoji bool) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r), (!emoji || bool(t)) && unicode.Is(emojis, r):
			return -1
		}
		return r
	}, s))
}

func size(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%dB", b)
	}
	value, unit := float64(b)/1024, 0
	for ; value >= 1024; value /= 1024 {
		unit++
	}
	return fmt.Sprintf("%.1f%ciB", value, "KMGTPE"[unit])
}

func Latency(ms int) lipgloss.Style {
	switch {
	case ms <= 150:
		return Green
	case ms <= 500:
		return Yellow
	}
	return Red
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
	s := int(max(0, d.Round(time.Second)).Seconds())
	m, h, days := s/60, s/3600, s/86400
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, h%24, m%60)
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m%60, s%60)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

func expiry(t time.Time) string {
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
			Gray.Render(size(used)),
			t.progress(float64(used)/float64(traffic.TotalBytes)),
			Gray.Render(size(traffic.TotalBytes)))
	case used > 0:
		usage = Gray.Render(size(used) + " used")
	default:
		usage = Gray.Render("No data")
	}
	if !traffic.ExpiresAt.IsZero() {
		usage += Gray.Render(" " + t.Sep() + " " + expiry(traffic.ExpiresAt))
	}
	return usage
}
