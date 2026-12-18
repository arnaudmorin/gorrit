package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arnaudmorin/gorrit/internal/gerrit"
)

// exchange is one follow-up question on a review note and the answer to it.
// None of it goes to Gerrit.
type exchange struct {
	Question string      `json:"question"`
	Answer   string      `json:"answer"`
	State    reviewState `json:"-"`
}

type askDoneMsg struct {
	id     string
	review *aiReview
	note   int
	line   *lineChat
	answer string
	err    error
}

// lineChat is a conversation the reviewer started on a diff line, outside
// the review notes.
type lineChat struct {
	Path string     `json:"path"`
	Side string     `json:"side"`
	Line int        `json:"line"`
	Code string     `json:"code"`
	Chat []exchange `json:"chat"`
}

// lineChats are the line conversations of a change on one patch set.
type lineChats struct {
	PatchSet int         `json:"patch_set"`
	Items    []*lineChat `json:"items"`
}

// chatFile is how the follow-ups of a review are kept next to it.
type chatFile struct {
	PatchSet int                   `json:"patch_set"`
	Notes    map[string][]exchange `json:"notes"`
}

func (s *reviewStore) chatPath(id string) string {
	return filepath.Join(s.dir, url.PathEscape(id)+".chat.json")
}

func (s *reviewStore) loadChat(id string, r *aiReview) {
	raw, err := os.ReadFile(s.chatPath(id))
	if err != nil {
		return
	}
	var f chatFile
	if json.Unmarshal(raw, &f) != nil || f.PatchSet != r.patchSet {
		return
	}
	for k, ex := range f.Notes {
		if i, err := strconv.Atoi(k); err == nil {
			if r.chat == nil {
				r.chat = map[int][]exchange{}
			}
			for j := range ex {
				ex[j].State = reviewDone
			}
			r.chat[i] = ex
		}
	}
}

func (s *reviewStore) saveChat(id string, r *aiReview) error {
	if s.dir == "" {
		return nil
	}
	f := chatFile{PatchSet: r.patchSet, Notes: map[string][]exchange{}}
	for i, ex := range r.chat {
		var done []exchange
		for _, e := range ex {
			if e.State == reviewDone {
				done = append(done, e)
			}
		}
		if len(done) > 0 {
			f.Notes[strconv.Itoa(i)] = done
		}
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.chatPath(id), raw, 0o600)
}

func (s *reviewStore) dropChat(id string) error {
	if s.dir == "" {
		return nil
	}
	if err := os.Remove(s.chatPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s *reviewStore) linesPath(id string) string {
	return filepath.Join(s.dir, url.PathEscape(id)+".lines.json")
}

// lineChatsOf returns the line conversations of id, read from dir the first
// time.
func (s *reviewStore) lineChatsOf(id string) *lineChats {
	if lc, ok := s.lines[id]; ok {
		return lc
	}
	lc := &lineChats{}
	if raw, err := os.ReadFile(s.linesPath(id)); s.dir != "" && err == nil {
		var f lineChats
		if json.Unmarshal(raw, &f) == nil {
			lc = &f
		}
		for _, c := range lc.Items {
			for j := range c.Chat {
				c.Chat[j].State = reviewDone
			}
		}
	}
	s.lines[id] = lc
	return lc
}

func (s *reviewStore) saveLines(id string) error {
	if s.dir == "" {
		return nil
	}
	f := lineChats{PatchSet: s.lines[id].PatchSet}
	for _, c := range s.lines[id].Items {
		done := *c
		done.Chat = slices.DeleteFunc(slices.Clone(c.Chat), func(e exchange) bool { return e.State != reviewDone })
		if len(done.Chat) > 0 {
			f.Items = append(f.Items, &done)
		}
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.linesPath(id), raw, 0o600)
}

func waiting(ex []exchange) bool {
	return len(ex) > 0 && ex[len(ex)-1].State == reviewRunning
}

// asking tells whether a question on note is waiting for its answer.
func (r *aiReview) asking(note int) bool {
	return waiting(r.chat[note])
}

func (r *aiReview) askingAny() bool {
	for i := range r.chat {
		if r.asking(i) {
			return true
		}
	}
	return false
}

// ask sends a follow-up question on a note of the current review of id.
func (s *reviewStore) ask(client *gerrit.Client, id string, note int, question string) tea.Cmd {
	r := s.byID[id]
	if r == nil || r.state != reviewDone || r.asking(note) {
		return nil
	}
	notes := parseNotes(r.output)
	if note < 0 || note >= len(notes) {
		return nil
	}
	prompt := askPrompt(r.output, notes[note], r.chat[note], question)
	if r.chat == nil {
		r.chat = map[int][]exchange{}
	}
	r.chat[note] = append(r.chat[note], exchange{Question: question, State: reviewRunning})
	return s.send(runAsk(client, id, s.askCommand, prompt, askDoneMsg{id: id, review: r, note: note}))
}

// askLine sends a question on line a of the change at patchSet, code being
// the text of that line. It goes on with the conversation already there.
func (s *reviewStore) askLine(client *gerrit.Client, id string, patchSet int, a lineAnchor, code, question string) tea.Cmd {
	lc := s.lineChatsOf(id)
	if lc.PatchSet != patchSet {
		lc = &lineChats{PatchSet: patchSet}
		s.lines[id] = lc
	}
	i := slices.IndexFunc(lc.Items, func(c *lineChat) bool { return c.anchor() == a })
	if i < 0 {
		lc.Items = append(lc.Items, &lineChat{Path: a.path, Side: a.side, Line: a.line, Code: code})
		i = len(lc.Items) - 1
	}
	c := lc.Items[i]
	if waiting(c.Chat) {
		return nil
	}
	prompt := linePrompt(c, question)
	c.Chat = append(c.Chat, exchange{Question: question, State: reviewRunning})
	return s.send(runAsk(client, id, s.askCommand, prompt, askDoneMsg{id: id, line: c}))
}

func (c *lineChat) anchor() lineAnchor {
	return lineAnchor{c.Path, c.Side, c.Line}
}

func (s *reviewStore) send(cmd tea.Cmd) tea.Cmd {
	cmds := []tea.Cmd{cmd}
	if !s.ticking {
		s.ticking = true
		cmds = append(cmds, reviewTick())
	}
	return tea.Batch(cmds...)
}

func (s *reviewStore) finishAsk(msg askDoneMsg) error {
	if msg.line != nil {
		if lc := s.lines[msg.id]; lc == nil || !slices.Contains(lc.Items, msg.line) || !settle(msg.line.Chat, msg) {
			return nil
		}
		return s.saveLines(msg.id)
	}
	r := s.byID[msg.id]
	if r != msg.review || !settle(r.chat[msg.note], msg) {
		return nil
	}
	return s.saveChat(msg.id, r)
}

// settle puts the answer in msg on the last question of ex and tells whether
// it is one to keep.
func settle(ex []exchange, msg askDoneMsg) bool {
	if !waiting(ex) {
		return false
	}
	last := &ex[len(ex)-1]
	if msg.err != nil {
		last.State, last.Answer = reviewFailed, msg.err.Error()
		return false
	}
	last.State, last.Answer = reviewDone, strings.TrimSpace(msg.answer)
	return true
}

// askPrompt gives the tool its review, the note under discussion and what
// was said about it so far. The patch follows it on stdin.
func askPrompt(review string, n reviewNote, chat []exchange, question string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You reviewed this Gerrit change earlier. Your review was:\n\n%s\n\n", review)
	fmt.Fprintf(&b, "The reviewer is asking about this finding of yours, on %s:%d:\n\n%s\n\n", n.path, n.line, n.text)
	writeChat(&b, chat, question)
	return b.String()
}

// linePrompt asks about a line of the change, with what was said about it so
// far.
func linePrompt(c *lineChat, question string) string {
	var b strings.Builder
	where := fmt.Sprintf("line %d of %s", c.Line, c.Path)
	switch {
	case c.Line == 0:
		where = "the file " + c.Path
	case c.Side == "PARENT":
		where = fmt.Sprintf("line %d of %s, removed by the change", c.Line, c.Path)
	}
	fmt.Fprintf(&b, "The reviewer of this Gerrit change is asking about %s", where)
	if c.Code != "" {
		fmt.Fprintf(&b, ":\n\n%s", c.Code)
	}
	b.WriteString("\n\n")
	writeChat(&b, c.Chat, question)
	return b.String()
}

func writeChat(b *strings.Builder, chat []exchange, question string) {
	for _, e := range chat {
		if e.State == reviewDone {
			fmt.Fprintf(b, "Question: %s\n\nYour answer: %s\n\n", e.Question, e.Answer)
		}
	}
	fmt.Fprintf(b, "Question: %s\n\nThe patch of the change follows.\n\n", question)
}

func runAsk(client *gerrit.Client, id, command, prompt string, msg askDoneMsg) tea.Cmd {
	return func() tea.Msg {
		done := func(answer string, err error) tea.Msg {
			msg.answer, msg.err = answer, err
			return msg
		}
		dir, err := os.MkdirTemp("", "gorrit-ask-")
		if err != nil {
			return done("", err)
		}
		defer os.RemoveAll(dir)
		cmd, patch, err := buildCommand(context.Background(), client, id, command, dir, true)
		if err != nil {
			return done("", err)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdin = strings.NewReader(prompt + string(patch))
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			if msg := lastLine(stderr.String()); msg != "" {
				err = fmt.Errorf("%w: %s", err, msg)
			}
			return done("", err)
		}
		return done(stdout.String(), nil)
	}
}
