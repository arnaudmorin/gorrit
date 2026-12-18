package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/arnaudmorin/gorrit/internal/gerrit"
)

const composeHeight = 5

// composeKind says what the composer at the bottom of the detail view posts.
type composeKind int

const (
	composeReply   composeKind = iota // answer to the selected thread
	composeComment                    // new inline comment on a diff line
	composeMessage                    // message on the change itself
	composeAsk                        // local question to the AI on a review note
)

func (k composeKind) placeholder() string {
	switch k {
	case composeComment:
		return "Write your comment…"
	case composeMessage:
		return "Write a message on the change…"
	case composeAsk:
		return "Ask a question, the answer stays local…"
	}
	return "Write your reply…"
}

func (m detailModel) startReply(text string, unresolved bool) (detailModel, tea.Cmd) {
	t := m.selectedThread()
	if t == nil {
		return m, nil
	}
	m.replyTo = *t
	m.unresolved = unresolved
	return m.openComposer(composeReply, text)
}

func (m detailModel) startNewComment(a lineAnchor, text string) (detailModel, tea.Cmd) {
	m.commentAt = a
	m.unresolved = true
	return m.openComposer(composeComment, text)
}

func (m detailModel) startMessage() (detailModel, tea.Cmd) {
	if m.change == nil {
		return m, nil
	}
	return m.openComposer(composeMessage, "")
}

// startAsk opens the composer for a question on the note at index i.
func (m detailModel) startAsk(i int) (detailModel, tea.Cmd) {
	n := m.notes()
	if waiting(n.chat[i]) {
		m.notice = styleMuted.Render(m.reviews.name + " is still answering ")
		return m, nil
	}
	if it := n.items[i]; it.asked {
		return m.startAskLine(lineAnchor{it.path, it.side, it.line}, it.text)
	}
	m.askNote, m.askAt = i, nil
	return m.openComposer(composeAsk, "")
}

// startAskLine opens the composer for a question on line a, code being its
// text.
func (m detailModel) startAskLine(a lineAnchor, code string) (detailModel, tea.Cmd) {
	m.askAt, m.askCode = &a, code
	return m.openComposer(composeAsk, "")
}

func (m detailModel) openComposer(kind composeKind, text string) (detailModel, tea.Cmd) {
	if kind != composeAsk && !m.client.Authenticated() {
		m.notice = styleError.Render("posting needs a username and token ")
		return m, nil
	}
	m.composing = true
	m.composeKind = kind
	m.compose.Placeholder = kind.placeholder()
	m.compose.SetValue(text)
	m.compose.Focus()
	m.layout()
	return m, textarea.Blink
}

func (m *detailModel) closeComposer() {
	m.composing = false
	m.compose.Reset()
	m.compose.Blur()
	m.layout()
}

func (m detailModel) updateCompose(msg tea.KeyMsg) (detailModel, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.closeComposer()
		return m, nil
	case "ctrl+u":
		if m.composeKind == composeComment || m.composeKind == composeReply {
			m.unresolved = !m.unresolved
		}
		return m, nil
	case "ctrl+s":
		text := strings.TrimSpace(m.compose.Value())
		if text == "" || m.sending {
			return m, nil
		}
		if m.composeKind == composeAsk {
			var cmd tea.Cmd
			if a := m.askAt; a != nil {
				cmd = m.reviews.askLine(m.client, m.id, m.change.CurrentRevisionNumber, *a, m.askCode, text)
				m.note = slices.IndexFunc(m.notes().items, func(n reviewNote) bool {
					return n.asked && lineAnchor{n.path, n.side, n.line} == *a
				})
			} else {
				cmd = m.reviews.ask(m.client, m.id, m.askNote, text)
				m.note = m.askNote
			}
			m.closeComposer()
			m.notice = styleYellow.Render(m.reviews.name + " is thinking… ")
			m.refreshContent()
			m.scrollToNote()
			return m, cmd
		}
		m.sending = true
		switch m.composeKind {
		case composeMessage:
			m.notice = styleYellow.Render("posting message… ")
			return m, m.sendMessage(text)
		case composeComment:
			m.notice = styleYellow.Render("posting comment… ")
			return m, m.sendNewComment(m.commentAt, text, m.unresolved)
		}
		m.notice = styleYellow.Render("posting reply… ")
		return m, m.sendReply(m.replyTo, text, m.unresolved)
	}
	var cmd tea.Cmd
	m.compose, cmd = m.compose.Update(msg)
	return m, cmd
}

func (m detailModel) sendMessage(text string) tea.Cmd {
	return m.review(gerrit.RevisionCurrent, gerrit.ReviewInput{Message: text})
}

func (m detailModel) sendNewComment(a lineAnchor, text string, unresolved bool) tea.Cmd {
	comment := gerrit.CommentInput{Line: a.line, Side: a.side, Message: text, Unresolved: &unresolved}
	input := gerrit.ReviewInput{Comments: map[string][]gerrit.CommentInput{a.path: {comment}}}
	return m.review(strconv.Itoa(m.change.CurrentRevisionNumber), input)
}

func (m detailModel) sendReply(t thread, text string, unresolved bool) tea.Cmd {
	input := gerrit.ReviewInput{Comments: map[string][]gerrit.CommentInput{t.path: {t.replyInput(text, unresolved)}}}
	return m.review(strconv.Itoa(t.root().PatchSet), input)
}

func (m detailModel) composeView() string {
	state := styleGreen.Render("resolved")
	if m.unresolved {
		state = styleRed.Render("unresolved")
	}
	var header string
	switch m.composeKind {
	case composeMessage:
		header = rule(fmt.Sprintf("Message on change %d", m.change.Number), m.width)
	case composeAsk:
		where := ""
		if m.askAt != nil {
			where = " about " + m.askAt.String()
		} else if items := m.notes().items; m.askNote < len(items) {
			where = fmt.Sprintf(" about %s:%d", items[m.askNote].path, items[m.askNote].line)
		}
		header = rule(fmt.Sprintf("Ask %s%s · stays local", m.reviews.name, where), m.width)
	case composeComment:
		header = rule("New comment on "+m.commentAt.String(), m.width-14) + "  " + state
	default:
		header = rule(fmt.Sprintf("Reply on %s %s", m.replyTo.path, commentLocation(m.replyTo.root())), m.width-14) + "  " + state
	}
	return header + "\n" + m.compose.View()
}
