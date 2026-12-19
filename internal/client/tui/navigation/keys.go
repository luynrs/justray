package navigation

import (
	"math"
	"sort"
)

type Action uint8

const (
	Move Action = iota + 1
	Reorder
	Page
	HalfPage
	Scroll
	Line
	Last
)

type Motion struct {
	Action    Action
	Count     int
	Direction int
}

type Keys struct {
	count   int
	pending bool
}

func (k *Keys) Reset() { *k = Keys{} }

func (k *Keys) Read(input string) (Motion, bool) {
	m := Motion{Count: max(k.count, 1), Direction: 1}
	if k.pending {
		k.Reset()
		if input == "g" {
			m.Action = Line
			return m, true
		}
		m.Count = 1
	}
	if len(input) == 1 && input[0] >= '0' && input[0] <= '9' {
		digit := int(input[0] - '0')
		if k.count > (math.MaxInt-digit)/10 {
			k.count = math.MaxInt
		} else {
			k.count = k.count*10 + digit
		}
		return Motion{}, true
	}
	switch input {
	case "g":
		k.pending = true
		return Motion{}, true
	case "up", "k":
		m.Action, m.Direction = Move, -1
	case "down", "j":
		m.Action = Move
	case "shift+up":
		m.Action, m.Direction = Reorder, -1
	case "shift+down":
		m.Action = Reorder
	case "pgup", "ctrl+b":
		m.Action, m.Direction = Page, -1
	case "pgdown", "ctrl+f":
		m.Action = Page
	case "ctrl+u":
		m.Action, m.Direction, m.Count = HalfPage, -1, k.count
	case "ctrl+d":
		m.Action, m.Count = HalfPage, k.count
	case "ctrl+y":
		m.Action, m.Direction = Scroll, -1
	case "ctrl+e":
		m.Action = Scroll
	case "home":
		m.Action, m.Count = Line, 1
	case "end":
		m.Action = Last
	case "G", "shift+g":
		m.Action = Last
		if k.count > 0 {
			m.Action = Line
		}
	}
	k.Reset()
	return m, m.Action != 0
}

func (m Motion) Distance(height, limit int) int {
	step := 1
	if m.Action == Page {
		step = max(height-1, 1)
	} else if m.Action == HalfPage && m.Count == 0 {
		step = max(height/2, 1)
	}
	if max(m.Count, 1) > limit/step {
		return m.Direction * limit
	}
	return m.Direction * max(m.Count, 1) * step
}

func (m Motion) Selection(cursor, count, height, lines int, position func(int) int) (int, int) {
	var scroll int
	switch m.Action {
	case Move:
		cursor += m.Distance(height, count)
	case Line:
		cursor = m.Count - 1
	case Last:
		cursor = count - 1
	case Page, HalfPage:
		scroll = m.Distance(height, lines)
		target := position(cursor) + scroll
		cursor = sort.Search(count, func(i int) bool { return position(i) >= target })
		if scroll < 0 && (cursor == count || position(cursor) != target) {
			cursor--
		}
	}
	return min(max(cursor, 0), count-1), scroll
}
