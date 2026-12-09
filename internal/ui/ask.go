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
	answer string
	err    error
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

// asking tells whether a question on note is waiting for its answer.
func (r *aiReview) asking(note int) bool {
	ex := r.chat[note]
	return len(ex) > 0 && ex[len(ex)-1].State == reviewRunning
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
	cmds := []tea.Cmd{runAsk(client, id, s.askCommand, r, note, prompt)}
	if !s.ticking {
		s.ticking = true
		cmds = append(cmds, reviewTick())
	}
	return tea.Batch(cmds...)
}

func (s *reviewStore) finishAsk(msg askDoneMsg) error {
	r := s.byID[msg.id]
	if r != msg.review || !r.asking(msg.note) {
		return nil
	}
	ex := r.chat[msg.note]
	last := &ex[len(ex)-1]
	if msg.err != nil {
		last.State, last.Answer = reviewFailed, msg.err.Error()
		return nil
	}
	last.State, last.Answer = reviewDone, strings.TrimSpace(msg.answer)
	return s.saveChat(msg.id, r)
}

// askPrompt gives the tool its review, the note under discussion and what
// was said about it so far. The patch follows it on stdin.
func askPrompt(review string, n reviewNote, chat []exchange, question string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You reviewed this Gerrit change earlier. Your review was:\n\n%s\n\n", review)
	fmt.Fprintf(&b, "The reviewer is asking about this finding of yours, on %s:%d:\n\n%s\n\n", n.path, n.line, n.text)
	for _, e := range chat {
		if e.State == reviewDone {
			fmt.Fprintf(&b, "Question: %s\n\nYour answer: %s\n\n", e.Question, e.Answer)
		}
	}
	fmt.Fprintf(&b, "Question: %s\n\nThe patch of the change follows.\n\n", question)
	return b.String()
}

func runAsk(client *gerrit.Client, id, command string, r *aiReview, note int, prompt string) tea.Cmd {
	return func() tea.Msg {
		done := func(answer string, err error) tea.Msg {
			return askDoneMsg{id: id, review: r, note: note, answer: answer, err: err}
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
