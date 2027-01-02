package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luynrs/justray/internal/client/tui/style"
)

func (m *Model) helpHintAt(click tea.MouseClickMsg) bool {
	if click.Button != tea.MouseLeft || !m.hasBody() || click.Y != m.h-2 || click.X >= m.w {
		return false
	}
	hint, helpLink := m.footerHint()
	return helpLink && click.X >= m.w-lipgloss.Width(hint)
}

func (m *Model) shortcuts(width int) string {
	keys := [][2]string{
		{m.terminal.Move(), "Move"}, {m.terminal.Fold(), "Fold"}, {m.terminal.Enter(), "Toggle"}, {"m", "Proxy / TUN"},
		{"a/d", "Add / Delete"}, {"t/T", "Ping one/all"}, {"r/R", "Refresh one/all"},
		{"o", "Settings"}, {"/", "Filter"}, {"q", "Quit"},
	}
	if m.dialog != nil {
		keys = [][2]string{
			{m.terminal.Move(), "Move"}, {m.terminal.Fold(), "Change"}, {m.terminal.Enter(), "Edit / toggle"},
			{"d", "Delete"}, {"shift", "Reorder with arrows"}, {"tab", "Switch tab"}, {"esc", "Save"}, {"q", "Cancel"},
		}
	}
	lines := make([]string, len(keys))
	columnWidth := 0
	for i, key := range keys {
		lines[i] = style.KeyHint(style.Pad(key[0], 6), key[1])
		columnWidth = max(columnWidth, lipgloss.Width(lines[i]))
	}
	if width >= columnWidth*2+2 {
		rows := (len(lines) + 1) / 2
		for i := range rows {
			if i+rows < len(lines) {
				lines[i] = style.Pad(lines[i], width/2) + lines[i+rows]
			}
		}
		lines = lines[:rows]
	}
	return ansi.Wrap(strings.Join(lines, "\n"), width, "")
}
