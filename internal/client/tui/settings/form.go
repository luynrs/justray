package settings

import (
	"cmp"
	"fmt"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luynrs/justray/internal/client/tui/style"
)

type row struct {
	*field
	index, start, end int
}

func (s *Model) count() int {
	fields := s.tabs[s.tab].fields
	count := 0
	for i := range fields {
		count += fields[i].rows()
	}
	return count
}

func (s *Model) bounds(i int) row {
	fields := s.tabs[s.tab].fields
	firstRow, topLine := 0, 0
	for j := range fields {
		f := &fields[j]
		n := f.rows()
		end := topLine + 1 + n
		// selected option fields expand end so rowAt's binary search stays monotonic
		if firstRow == s.cursor {
			end += max(f.options()-1, 0)
		}
		if i >= firstRow+n {
			firstRow, topLine = firstRow+n, end+1
			continue
		}
		if f.rules == nil {
			return row{field: f, start: topLine, end: end}
		}
		ruleIndex := i - firstRow
		start := topLine + 1 + ruleIndex
		return row{field: f, index: ruleIndex, start: start, end: start + 1}
	}
	return row{}
}

func (s *Model) rowAt(y int) int {
	return sort.Search(s.count(), func(i int) bool { return s.bounds(i).end > y })
}

func (s *Model) contentHeight() int { return s.bounds(s.count() - 1).end }

func (s *Model) Resize(width, height int) {
	s.width, s.height = width, max(height, 1)
	style.ResizeInput(&s.input, width-8)
	s.clamp()
}

func (s *Model) clamp() {
	s.scrollBy(0)
	r := s.at()
	if r.options() > 0 {
		position := r.start + 1 + s.option
		s.scroll = min(max(s.scroll, position-s.height+1), position)
	} else if s.Editing() {
		s.scroll = min(max(s.scroll, r.end-s.height), r.end-1)
	}
}

func (s *Model) reveal() {
	r := s.at()
	end := min(r.end, r.start+s.height)
	s.scroll = min(max(s.scroll, end-s.height), r.start)
	s.clamp()
}

func (s *Model) scrollBy(delta int) {
	s.scroll = min(max(s.scroll+delta, 0), max(s.contentHeight()-s.height, 0))
}

func (s *Model) shownTabs() (int, []tab) {
	width := 0
	for _, t := range s.tabs {
		width += style.SegmentWidth(" " + t.name + " ")
	}
	if width > s.width-lipgloss.Width(style.Title())-2 {
		return s.tab, s.tabs[s.tab : s.tab+1]
	}
	return 0, s.tabs
}

func (s *Model) TabBar() string {
	first, visible := s.shownTabs()
	terminal := s.Terminal()
	var b strings.Builder
	for i, t := range visible {
		b.WriteString(terminal.Segment(" "+t.name+" ", first+i == s.tab))
	}
	return b.String()
}

func (s *Model) tabAt(x int) (int, bool) {
	pos := style.RightStart(s.width, lipgloss.Width(style.Title()), lipgloss.Width(s.TabBar()))
	first, visible := s.shownTabs()
	for i, t := range visible {
		w := style.SegmentWidth(" " + t.name + " ")
		if x >= pos && x < pos+w {
			return first + i, true
		}
		pos += w
	}
	return 0, false
}

func (s *Model) View() string {
	terminal := s.Terminal()
	lines := make([]string, min(s.height, s.contentHeight()-s.scroll))
	put := func(y int, line string) {
		if y >= 0 && y < len(lines) {
			lines[y] = style.Clip(line, s.width)
		}
	}
	for i, count := s.rowAt(s.scroll), s.count(); i < count; i++ {
		r := s.bounds(i)
		y := r.start - s.scroll
		if r.rules != nil && r.index == 0 {
			put(y-1, "  "+r.name+" "+style.Gray.Render(fmt.Sprintf("(%d)", len(*r.rules))))
		}
		if y >= len(lines) {
			break
		}
		selected := i == s.cursor
		bar := "  "
		if selected {
			bar = style.Cyan.Render(terminal.Bar())
		}
		if r.rules != nil {
			prefix, body := "+ ", "Add rule"
			if r.removable() {
				prefix, body = terminal.Sep()+" ", terminal.Sanitize(r.value(), true)
			}
			if selected && s.Editing() {
				body = s.input.View()
			} else if !selected {
				body = style.Gray.Render(body)
			}
			put(y, bar+style.Gray.Render(prefix)+body)
			continue
		}
		put(y, bar+r.name)
		switch {
		case selected && s.Editing():
			put(y+1, bar+s.input.View())
		case selected && r.options() > 0:
			for j := range r.options() {
				put(y+1+j, bar+r.option(j, j == s.option, terminal))
			}
		default:
			value := cmp.Or(r.value(), r.hint, "Auto")
			if len(r.enum) > 0 {
				value = label(value)
			}
			put(y+1, bar+style.Gray.Render(value))
		}
	}
	return strings.Join(lines, "\n")
}

func (f *field) option(i int, selected bool, terminal style.Terminal) string {
	var name string
	var checked bool
	if len(f.multi) > 0 {
		name, checked = f.multi[i].name, *f.multi[i].value == "on"
	} else {
		name, checked = label(f.enum[i]), f.enum[i] == *f.text
	}
	marker, text := style.Gray, style.Gray
	if checked {
		marker = style.Cyan
	}
	if selected {
		text = style.Cyan
	}
	return marker.Render(terminal.Dot(checked)) + " " + text.Render(name)
}

func label(value string) string {
	switch value {
	case "ipv4":
		return "IPv4"
	case "ipv6":
		return "IPv6"
	case "gvisor":
		return "gVisor"
	}
	return strings.ToUpper(value[:1]) + value[1:]
}
