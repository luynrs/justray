package tui

import (
	"cmp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/client/tui/tree"
	"github.com/luynrs/justray/internal/ipc"
)

const (
	modeProxy = " Proxy "
	modeTun   = "  TUN  "
)

func modeAt(x, w, leftWidth int) (tun, ok bool) {
	proxyW, tunW := style.SegmentWidth(modeProxy), style.SegmentWidth(modeTun)
	start := style.RightStart(w, leftWidth, proxyW+tunW)
	return x >= start+proxyW, x >= start && x < w
}

func (m *Model) View() tea.View {
	v := tea.NewView(m.content())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = true
	v.WindowTitle = "JustRay"
	return v
}

func (m *Model) content() string {
	if m.quitting || m.w <= 0 || m.h <= 0 {
		return ""
	}

	content := m.title()
	if m.hasBody() {
		var body string
		if m.dialog != nil {
			body = m.dialog.View()
		} else {
			body = m.tree()
		}
		content = style.Fit(content+"\n\n"+body, m.h-footerLines) + "\n\n" + m.footer() + "\n"
		err := m.err
		if !m.connecting && m.offline != ipc.ErrNoDaemon {
			err = cmp.Or(err, style.ErrorText(m.offline))
		}
		if m.dialog != nil {
			err = cmp.Or(m.dialog.Err(), err)
		}
		if m.dialog == nil && (m.filter.Focused() || m.filter.Value() != "" && err == "") {
			content += style.Clip(m.filter.View(), m.w)
		} else if err != "" {
			errStyle := style.Red
			if strings.HasPrefix(err, "Warning: ") {
				errStyle = style.Yellow
			}
			content += style.Clip(errStyle.Bold(true).Italic(true).Render(m.terminal.Sanitize(err, true)), m.w)
		}
	}
	if m.activeModal != modalNone {
		return m.modal(content)
	}
	return content
}

func (m *Model) title() string {
	var right string
	if m.dialog != nil {
		right = m.dialog.TabBar()
	} else {
		right = m.terminal.Segment(modeProxy, !m.snapshot.Status.Tun) + m.terminal.Segment(modeTun, m.snapshot.Status.Tun)
	}
	return style.Clip(style.Flush(style.Title(), right, m.w), m.w)
}

func (m *Model) tree() string {
	data := m.data()
	h := m.height()
	rows := m.list.Rows

	lines := make([]string, 0, h)

	switch {
	case len(rows) > 0:
		cursor := m.list.Position(m.cursor)
		for i, r := range rows[m.scroll:min(m.scroll+h, len(rows))] {
			pos := m.scroll + i
			selected := pos == cursor || (r.Kind == tree.Meta && cursor >= 0 && pos == cursor+1 && rows[cursor].Kind == tree.Header)
			lines = append(lines, style.Clip(data.Render(r, selected, m.w), m.w))
		}
	case m.filter.Value() != "":
		lines = append(lines, style.Clip("    "+style.Gray.Render("No matches: "+m.filter.Value()), m.w))
	default:
		lines = append(lines, style.Clip("    "+style.Gray.Render("No subscriptions. Press ")+style.Bold.Render("a")+style.Gray.Render(" to add one"), m.w))
	}

	return strings.Join(lines, "\n")
}

func (m *Model) footer() string {
	connected := m.connected()
	connecting := m.connecting || m.offline == nil && m.snapshot.Status.Busy
	icon, iconStyle := m.terminal.Dot(connected), style.Gray
	switch {
	case m.starting || connecting || m.importing > 0:
		icon, iconStyle = m.spin.View(), style.Yellow
	case connected:
		iconStyle = style.Green
	}

	var label string
	switch {
	case connected:
		label = m.terminal.Sanitize(m.snapshot.Status.NodeName, m.emoji()) + " " + style.Gray.Render(m.terminal.Sep()) + " " + style.Uptime(m.snapshot.Status.Uptime())
	case m.starting:
		label = style.Gray.Render("starting daemon")
	case connecting:
		label = style.Gray.Render("connecting")
	case m.importing > 0:
		label = style.Gray.Render("importing")
	default:
		label = style.Gray.Render("disconnected")
	}

	status := iconStyle.Render(icon) + " " + label

	hint, _ := m.footerHint()
	hintWidth := lipgloss.Width(hint)
	width := max(m.w-hintWidth-2, 0)
	status = ansi.Truncate(status, width, strings.Repeat(".", min(3, width)))
	return style.Pad(status, max(m.w-hintWidth, 0)) + hint
}

func (m *Model) footerHint() (hint string, help bool) {
	switch {
	case m.activeModal != modalNone:
		return m.terminal.KeyHints(m.w, [2]string{"esc", "cancel"}), false
	case m.editing():
		return m.terminal.KeyHints(m.w, [2]string{m.terminal.Enter(), "apply"}, [2]string{"esc", "cancel"}), false
	case m.dialog != nil && m.dialog.Changed():
		return m.terminal.KeyHints(m.w, [2]string{"esc", "save"}, [2]string{"q", "cancel"}), false
	}
	return m.terminal.KeyHints(max(m.w-4, 1), [2]string{"?", "shortcuts"}), true
}
