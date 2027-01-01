package tui

import (
	"fmt"
	"image"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/luynrs/justray/internal/client/tui/navigation"
	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/client/tui/tree"
)

type modalKind uint8

const (
	modalNone modalKind = iota
	modalAdd
	modalHelp
	modalDelete
)

func (m *Model) resizeModal() {
	if m.activeModal == modalNone {
		return
	}
	width, height := min(max(m.w-4, 1), 60), min(max(m.h, 1), 9)
	if m.w < 28 {
		width = max(m.w, 1)
	}
	if m.activeModal == modalHelp {
		height = max(m.h-2, 1)
	}
	insetX, insetY := 0, 0
	if width >= 4 && height >= 3 {
		insetX = 1 + min(2, (width-3)/2)
	}
	var shortcuts string
	if m.activeModal == modalHelp {
		shortcuts = m.shortcuts(width - 2*insetX)
		height = min(height, lipgloss.Height(shortcuts)+4)
	}
	if insetX > 0 {
		insetY = 1 + min(1, (height-3)/2)
	}
	left, top := max((m.w-width)/2, 0), max((m.h-height)/2, 0)
	if m.hasBody() && top+height > m.h-2 {
		if insetY == 2 {
			insetY--
			height -= 2
		} else {
			top = 0
		}
	}
	m.modalBounds = image.Rect(left, top, left+width, top+height)
	body := image.Rect(left+insetX, top+insetY, left+width-insetX, top+height-insetY)
	m.modalBody = body
	switch m.activeModal {
	case modalAdd:
		m.editor.SetWidth(body.Dx())
		m.editor.SetHeight(body.Dy())
	case modalHelp:
		m.help.SetWidth(body.Dx())
		m.help.SetHeight(body.Dy())
		m.help.SetContent(shortcuts)
	}
}

func (m *Model) closeModal() {
	m.navigation.Reset()
	m.activeModal = modalNone
	m.deleteTarget = tree.Row{}
	m.editor.Blur()
}

func (m *Model) updateModal(msg tea.Msg) tea.Cmd {
	var key string
	if pressed, ok := msg.(tea.KeyPressMsg); ok {
		key = pressed.String()
		if key == "esc" || (key == "?" && m.activeModal == modalHelp) {
			m.closeModal()
			return nil
		}
	}
	if event, ok := msg.(tea.MouseMsg); ok {
		m.navigation.Reset()
		if m.activeModal != modalHelp {
			return nil
		}
		mouse := event.Mouse()
		if !image.Pt(mouse.X, mouse.Y).In(m.modalBody) {
			return nil
		}
	}
	var cmd tea.Cmd
	switch m.activeModal {
	case modalHelp:
		if key != "" {
			if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
				m.navigation.Reset()
				return nil
			}
			if motion, handled := m.navigation.Read(key); handled {
				switch motion.Action {
				case navigation.Move, navigation.Scroll, navigation.Page, navigation.HalfPage:
					m.help.SetYOffset(m.help.YOffset() + motion.Distance(m.help.Height(), m.help.TotalLineCount()))
				case navigation.Line:
					m.help.GotoTop()
				case navigation.Last:
					m.help.GotoBottom()
				}
				return nil
			}
		}
		m.help, cmd = m.help.Update(msg)
	case modalAdd:
		if key == "enter" {
			url := strings.TrimSpace(m.editor.Value())
			m.closeModal()
			if url == "" {
				return nil
			}
			m.importing++
			m.err = ""
			return func() tea.Msg {
				return imported{err: request(m.start, func() error {
					_, err := m.client.AddSubscription(m.watch, url)
					return err
				})}
			}
		}
		m.editor, cmd = m.editor.Update(msg)
	case modalDelete:
		if key == "enter" {
			target := m.deleteTarget
			m.closeModal()
			return action(false, m.start, func() error {
				if target.Kind == tree.Header {
					return m.client.RemoveSubscription(m.watch, target.Sub.SubscriptionID)
				}
				return m.client.RemoveNode(m.watch, target.Node.Ref())
			})
		}
	}
	return cmd
}

func (m *Model) modal(background string) string {
	bounds, body := m.modalBounds, m.modalBody
	var title, content string
	switch m.activeModal {
	case modalAdd:
		title = "Add"
		editor := m.editor
		if editor.Value() == "" {
			editorStyles := editor.Styles()
			editorStyles.Focused.CursorLine = style.Gray
			editor.SetStyles(editorStyles)
		}
		content = editor.View()
	case modalHelp:
		title = "Shortcuts"
		content = m.help.View()
	case modalDelete:
		title = "Delete"
		name := m.deleteTarget.Sub.Name
		if m.deleteTarget.Kind == tree.Node {
			name = m.deleteTarget.Node.Name
		}
		const question = "Do you really want to delete "
		warning := ansi.Hardwrap("This action can't be undone.", body.Dx(), true)
		questionLines := max(body.Dy()-lipgloss.Height(warning), 1)
		name = ansi.Truncate(m.terminal.Sanitize(name, m.emoji()), max(body.Dx()*questionLines-len(question)-1, 0), "...")
		content = ansi.Hardwrap(question+style.Bold.Render(name)+"?", body.Dx(), true) + "\n" + warning
	}
	width, height := bounds.Dx(), bounds.Dy()
	if width < 4 || height < 3 {
		return style.Fit(style.Clip(content, width), height)
	}
	content = style.Fit(style.Clip(content, body.Dx()), body.Dy())
	border := lipgloss.RoundedBorder()
	if m.terminal {
		border = lipgloss.ASCIIBorder()
	}
	window := lipgloss.NewStyle().Border(border).BorderForeground(style.Blue.GetForeground()).
		Padding(body.Min.Y-bounds.Min.Y-1, body.Min.X-bounds.Min.X-1).
		Width(width).Height(height).Render(content)
	frame := strings.Split(window, "\n")
	titlePadding := min(2, width-4)
	title = ansi.Truncate(title, width-4-titlePadding, "")
	frame[0] = style.Blue.Render(border.TopLeft+strings.Repeat(border.Top, titlePadding)+" ") + style.Bold.Render(title) +
		style.Blue.Render(" "+strings.Repeat(border.Top, width-4-titlePadding-lipgloss.Width(title))+border.TopRight)
	if m.activeModal == modalAdd || m.activeModal == modalDelete {
		hint := style.KeyHint(m.terminal.Enter(), "submit")
		hintWidth := lipgloss.Width(hint)
		if width >= hintWidth+6 {
			frame[height-1] = style.Blue.Render(border.BottomLeft+strings.Repeat(border.Bottom, width-hintWidth-6)+" ") +
				hint + style.Blue.Render(" "+strings.Repeat(border.Bottom, 2)+border.BottomRight)
		}
	}
	canvas := lipgloss.NewCanvas(m.w, m.h).Compose(lipgloss.NewLayer(background))
	for row := range canvas.Height() {
		for column := range canvas.Width() {
			cellStyle := &canvas.CellAt(column, row).Style
			cellStyle.Attrs |= uv.AttrFaint
			if foreground := m.dimmedColors[cellStyle.Fg]; foreground != nil {
				cellStyle.Fg = foreground
				cellStyle.Attrs &^= uv.AttrFaint
			}
			if cellStyle.Bg != nil {
				cellStyle.Bg = m.dimmedColors[cellStyle.Bg]
			}
		}
	}
	lipgloss.NewLayer(strings.Join(frame, "\n")).Draw(canvas, bounds)
	return canvas.Render()
}

func (m *Model) updateColors(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.ColorProfileMsg:
		clear(m.dimmedColors)
		if msg.Profile < colorprofile.ANSI256 {
			return nil
		}
		var query []byte
		for i := range 16 {
			query = fmt.Appendf(query, "\x1b]4;%d;?\x1b\\", i)
		}
		return tea.Batch(tea.Raw(string(query)), tea.RequestForegroundColor)

	case tea.ForegroundColorMsg:
		m.dimmedColors[nil] = lipgloss.Darken(msg.Color, 0.35) // nil key = default

	case uv.UnknownOscEvent:
		var i uint
		var value string
		if _, err := fmt.Sscanf(strings.TrimRight(string(msg), "\a\x1b\\"), "\x1b]4;%d;%s", &i, &value); err == nil && i < 16 {
			if parsed := ansi.XParseColor(value); parsed != nil {
				m.dimmedColors[ansi.BasicColor(i)] = lipgloss.Darken(parsed, 0.35)
			}
		}
	}
	return nil
}
