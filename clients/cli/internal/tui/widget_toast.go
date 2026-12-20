package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type toastLevel int

const (
	toastInfo toastLevel = iota
	toastSuccess
	toastWarning
	toastError
)

type toastItem struct {
	text   string
	level  toastLevel
	expiry time.Time
}

const (
	toastTTL = 4 * time.Second
	toastMax = 4
)

func (s *ChatScreen) addToast(level toastLevel, text string) {
	s.toasts = append(s.toasts, toastItem{
		text:   text,
		level:  level,
		expiry: time.Now().Add(toastTTL),
	})
	if len(s.toasts) > toastMax {
		s.toasts = s.toasts[len(s.toasts)-toastMax:]
	}
}

func (s *ChatScreen) pruneToasts() bool {
	now := time.Now()
	kept := s.toasts[:0]
	for _, t := range s.toasts {
		if t.expiry.After(now) {
			kept = append(kept, t)
		}
	}
	s.toasts = kept
	return len(s.toasts) > 0
}

func (s *ChatScreen) toastColor(l toastLevel) (color, icon string) {
	switch l {
	case toastSuccess:
		return s.theme.Success, "✓"
	case toastWarning:
		return s.theme.Warning, "!"
	case toastError:
		return s.theme.Error, "✗"
	default:
		return s.theme.Info, "i"
	}
}

func (s *ChatScreen) renderToast(t toastItem, maxW int) string {
	col, icon := s.toastColor(t.level)
	body := oneLine(t.text, maxW-4)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(col)).
		Background(lipgloss.Color(s.theme.BackgroundPanel)).
		Foreground(lipgloss.Color(s.theme.Text)).
		Padding(0, 1).
		MaxWidth(maxW).
		Render(lipgloss.NewStyle().Foreground(lipgloss.Color(col)).Render(icon) + " " + body)
}

func (s *ChatScreen) overlayToasts(base string) string {
	if len(s.toasts) == 0 || s.width == 0 {
		return base
	}
	maxW := s.width / 3
	if maxW < 26 {
		maxW = 26
	}
	cards := make([]string, 0, len(s.toasts))
	for _, t := range s.toasts {
		cards = append(cards, s.renderToast(t, maxW))
	}
	stack := lipgloss.JoinVertical(lipgloss.Right, cards...)
	stackLines := strings.Split(stack, "\n")
	stackW := lipgloss.Width(stack)

	bodyW := s.width - computeSidebarWidth(s.width) - bodySidebarGap
	if bodyW < 30 {
		bodyW = 30
	}
	x := bodyW - stackW - 1
	if x < 0 {
		x = 0
	}
	lines := strings.Split(base, "\n")
	startY := len(lines) - len(stackLines) - (s.input.Height() + 1)
	if startY < 0 {
		startY = 0
	}
	for i, tline := range stackLines {
		y := startY + i
		if y < 0 || y >= len(lines) {
			continue
		}
		bl := lines[y]
		blW := lipgloss.Width(bl)
		left := ansi.Truncate(bl, x, "")
		if w := lipgloss.Width(left); w < x {
			left += strings.Repeat(" ", x-w)
		}
		rest := ""
		if end := x + lipgloss.Width(tline); end < blW {
			rest = ansi.Cut(bl, end, blW)
		}
		lines[y] = left + tline + rest
	}
	return strings.Join(lines, "\n")
}

func (s *ChatScreen) shimmering() bool {
	return s.pendingTurn
}

var shimmerGlyphs = []string{"·", "◦", "◇", "◈", "◆", "◼", "◆", "◈", "◇", "◦"}

const shimmerSlow = 2

func (s *ChatScreen) renderShimmer() string {
	hot := lipgloss.NewStyle().Foreground(lipgloss.Color(s.theme.Primary)).Bold(true)
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(s.theme.TextMuted))

	faint := muted.Faint(true)
	glyph := shimmerGlyphs[(s.shimmerFrame/shimmerSlow)%len(shimmerGlyphs)]
	line := muted.Render("  ") + hot.Render(glyph)

	if s.compacting {
		line += faint.Render("  ⟢ compacting context…")
		return line
	}

	tok := s.turnTokens
	if tok > 0 {

		prefix := "~"
		if s.turnTokensExact {
			prefix = ""
		}
		line += faint.Render(fmt.Sprintf("  %s%s tokens", prefix, humanizeTokens(tok)))
	}
	return line
}
