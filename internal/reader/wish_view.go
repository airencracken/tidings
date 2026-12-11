//go:build !no_ssh

// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var wishShelves = []struct{ id, label string }{
	{"unread", "Unread"}, {"saved", "Saved"}, {"all", "All stories"}, {interestView, "Interest matches"},
	{sharedShelfView, "From your people"},
}

// sharedShelfView is the SSH name for stories other members sent.
const sharedShelfView = "shared"

type wishModel struct {
	app                           *App
	ctx                           context.Context
	account                       func() (User, error)
	width, height                 int
	shelf, page, selected, offset int
	storyID                       int64
	entries                       []Entry
	story                         Entry
	wrapped                       []string
	more, loading                 bool
	generation                    uint64
	message                       string
}

type wishResult struct {
	generation    uint64
	entries       []Entry
	story         Entry
	more, revoked bool
	err           error
}

func (m wishModel) Init() tea.Cmd { return tea.Batch(m.load("", false, false), wishTick()) }

func (m wishModel) load(action string, value bool, opened bool) tea.Cmd {
	return func() tea.Msg {
		result := wishResult{generation: m.generation}
		user, err := m.account()
		if err != nil {
			result.revoked = true
			return result
		}
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		if action != "" && m.storyID != 0 {
			if err := m.app.Store.SetState(ctx, user.ID, m.storyID, action, value); err != nil {
				result.err = err
				return result
			}
		}
		if m.storyID != 0 {
			result.story, result.err = m.app.Store.Entry(ctx, user.ID, m.storyID)
			if opened && result.err == nil {
				if err := m.app.Store.recordStoryVisit(ctx, user.ID, m.storyID, time.Now()); err != nil && ctx.Err() == nil {
					slog.Warn("could not record a story opening", "error", err)
				}
				if err := m.app.Store.markSharesOpened(ctx, user.ID, m.storyID, time.Now()); err != nil && ctx.Err() == nil {
					slog.Warn("could not record a shared story opening", "error", err)
				}
			}
		} else if wishShelves[m.shelf].id == sharedShelfView {
			result.entries, result.more, result.err = m.app.Store.sharedEntries(ctx, user.ID, m.page)
		} else {
			result.entries, result.more, result.err = m.app.Store.Entries(ctx, user.ID, Filter{View: wishShelves[m.shelf].id, Page: m.page})
		}
		return result
	}
}

func (m wishModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		if m.width != msg.Width {
			m.width, m.height = msg.Width, msg.Height
			m.reflow()
		} else {
			m.height = msg.Height
			m.offset = min(m.offset, m.lastLine())
		}
	case wishCheck:
		if _, err := m.account(); err != nil {
			return m, tea.Quit
		}
		return m, wishTick()
	case wishResult:
		if msg.revoked {
			return m, tea.Quit
		}
		if msg.generation != m.generation {
			return m, nil
		}
		m.loading = false
		if msg.err != nil {
			m.story, m.wrapped = Entry{}, nil
			m.entries = nil
			m.message = "This view is unavailable. Press r to reload."
			return m, nil
		}
		if m.storyID != 0 {
			m.story = msg.story
			m.reflow()
		} else {
			m.entries, m.more = msg.entries, msg.more
			m.selected = min(m.selected, max(0, len(m.entries)-1))
		}
	case tea.KeyPressMsg:
		key := msg.String()
		if key == "q" || key == "ctrl+c" {
			return m, tea.Quit
		}
		if m.loading && key != "esc" {
			return m, nil
		}
		switch key {
		case "tab", "shift+tab":
			step := 1
			if key == "shift+tab" {
				step = len(wishShelves) - 1
			}
			m.shelf = (m.shelf + step) % len(wishShelves)
			m.page, m.selected, m.storyID = 0, 0, 0
		case "esc", "left":
			if m.storyID == 0 {
				return m, nil
			}
			m.storyID = 0
		case "enter", "right":
			if m.storyID != 0 || len(m.entries) == 0 {
				return m, nil
			}
			m.storyID = m.entries[m.selected].ID
		case "j", "down", "k", "up":
			step := 1
			if key == "k" || key == "up" {
				step = -1
			}
			if m.storyID != 0 {
				m.offset = min(m.lastLine(), max(0, m.offset+step))
			} else {
				m.selected = max(0, min(len(m.entries)-1, m.selected+step))
			}
			return m, nil
		case "home", "end":
			if m.storyID != 0 {
				m.offset = 0
				if key == "end" {
					m.offset = m.lastLine()
				}
			} else {
				m.selected = 0
				if key == "end" {
					m.selected = max(0, len(m.entries)-1)
				}
			}
			return m, nil
		case "pgdown", "pgup", "space", " ", "backspace":
			if m.storyID != 0 {
				step := max(1, min(m.height, 200)-3)
				if key == "pgup" || key == "backspace" {
					step = -step
				}
				m.offset = min(m.lastLine(), max(0, m.offset+step))
				return m, nil
			}
			if key == "pgdown" && m.more {
				m.page++
			} else if key == "pgup" && m.page > 0 {
				m.page--
			} else {
				return m, nil
			}
			m.selected = 0
		case "m", "s", "x":
			if m.story.ID == 0 {
				return m, nil
			}
			action, value := "read", !m.story.Read
			if key == "s" {
				action, value = "saved", !m.story.Saved
			} else if key == "x" {
				action, value = "skipped", !m.story.Skipped
			}
			m.generation++
			m.loading = true
			return m, m.load(action, value, false)
		case "r":
		default:
			return m, nil
		}
		m.generation++
		m.loading, m.offset, m.message = true, 0, ""
		m.story, m.wrapped = Entry{}, nil
		return m, m.load("", false, key == "enter" || key == "right")
	}
	return m, nil
}

// Cache only this session's current story, at its current terminal width.
func (m wishModel) storyLines(width int) []string {
	if m.wrapped != nil {
		return m.wrapped
	}
	body := wishText(m.story.Body, true)
	source := wishText(m.story.Source, false)
	state := ""
	if m.story.Read {
		state += "  [read]"
	}
	if m.story.Saved {
		state += "  [saved]"
	}
	if m.story.Skipped {
		state += "  [skipped]"
	}
	body = source + state + "\n\n" + body + "\n\n" + wishText(m.story.URL, false)
	if m.story.AudioURL != "" {
		// The terminal cannot play audio; show where to find it.
		episode := "Episode"
		if m.story.AudioDuration > 0 {
			episode += " (" + clock(m.story.AudioDuration) + ")"
		}
		body += "\n" + episode + ": " + wishText(m.story.AudioURL, false)
	}
	return strings.Split(ansi.Hardwrap(body, width, true), "\n")
}

func (m *wishModel) reflow() {
	m.wrapped = nil
	if m.story.ID != 0 {
		m.wrapped = m.storyLines(max(1, min(m.width, 240)))
		m.offset = min(m.offset, m.lastLine())
	}
}

func (m wishModel) lastLine() int {
	return max(0, len(m.wrapped)-max(1, min(m.height, 200)-2))
}

func (m wishModel) View() tea.View {
	width, height := max(1, min(m.width, 240)), max(1, min(m.height, 200))
	title := "Tidings  /  " + wishShelves[m.shelf].label
	if m.story.ID != 0 {
		title = wishText(m.story.Title, false)
	}
	header := lipgloss.NewStyle().Bold(true).Render(ansi.Truncate(title, width, ""))
	var content []string
	room := max(0, height-2)
	switch {
	case m.loading:
		content = []string{"Loading..."}
	case m.message != "":
		content = []string{m.message}
	case m.storyID != 0:
		lines := m.storyLines(width)
		start := min(m.offset, max(0, len(lines)-room))
		content = lines[start:]
	case len(m.entries) == 0:
		content = []string{"No stories on this shelf."}
	default:
		start := max(0, m.selected-room+1)
		for i, story := range m.entries[start:] {
			marker := "  "
			if i+start == m.selected {
				marker = "> "
			}
			line := marker + wishText(story.Title, false) + "  -  " + wishText(story.Source, false)
			if wishShelves[m.shelf].id == sharedShelfView && story.RecommendationReason != "" {
				line += "  (" + wishText(story.RecommendationReason, false) + ")"
			}
			content = append(content, line)
		}
	}
	lines := []string{header}
	for _, line := range content[:min(len(content), room)] {
		lines = append(lines, ansi.Truncate(line, width, ""))
	}
	if height > 1 {
		help := fmt.Sprintf("Page %d  Tab: shelf  j/k: move  Enter: read  PgUp/PgDn: page  q: quit", m.page+1)
		if m.storyID != 0 {
			help = "Esc: back  m: read  s: save  x: skip  Space: scroll  q: quit"
			if last := m.lastLine(); last > 0 {
				help = fmt.Sprintf("%3d%%  %s", 100*m.offset/last, help)
			}
		}
		lines = append(lines, ansi.Truncate(help, width, ""))
	}
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	return view
}
