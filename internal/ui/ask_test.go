package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestAskAboutNote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/patch") {
			w.Write([]byte("ZGlmZiAtLWdpdCBhL2YgYi9mCg=="))
			return
		}
		t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
	}))
	defer srv.Close()
	m := diffDetail(t, 60, srv.URL)
	m.reviews.dir = t.TempDir()
	m.reviews.askCommand = `awk '/^Question: /{q=substr($0, 11)} /^diff --git/{n++} END{print q; print n}'`

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("A")})
	if m.composing {
		t.Fatal("A off a note line opened the composer")
	}
	m = click(m, m.noteAt[0].start)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	if !m.composing || m.composeKind != composeAsk || m.askNote != 0 {
		t.Fatalf("composing %v kind %v", m.composing, m.composeKind)
	}
	if !strings.Contains(ansiStrip(m.composeView()), "Ask claude about f.py:11") {
		t.Fatal(ansiStrip(m.composeView()))
	}
	m.compose.SetValue("why >=?")
	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if cmd == nil || m.composing {
		t.Fatal("ask not sent")
	}
	if !strings.Contains(ansiStrip(m.viewport.View()), "thinking…") {
		t.Fatal(ansiStrip(m.viewport.View()))
	}
	r := m.reviews.byID[m.id]
	msg := runAsk(m.client, m.id, m.reviews.askCommand, r, 0, askPrompt(r.output, m.notes().items[0], nil, "why >=?"))().(askDoneMsg)
	if msg.err != nil || msg.answer != "why >=?\n1\n" {
		t.Fatalf("got %+v", msg)
	}
	if err := m.reviews.finishAsk(msg); err != nil {
		t.Fatal(err)
	}
	m.refreshReview(m.id)
	content := ansiStrip(m.viewport.View())
	if !strings.Contains(content, "you ›") || !strings.Contains(content, "claude ›") || !strings.Contains(content, "1") {
		t.Fatal(content)
	}

	prompt := askPrompt(r.output, m.notes().items[0], r.chat[0], "and now?")
	if !strings.Contains(prompt, "Your answer: why >=?\n1") || !strings.Contains(prompt, "on f.py:11:\n\noff by one") {
		t.Fatal(prompt)
	}

	m.reviews.save(m.id, r)
	reloaded := newReviewStore("claude", "", "", m.reviews.dir)
	if ex := reloaded.byID[m.id].chat[0]; len(ex) != 1 || ex[0].Answer != "why >=?\n1" || ex[0].State != reviewDone {
		t.Fatalf("reloaded %+v", ex)
	}
	if err := reloaded.finish(reviewDoneMsg{id: m.id, patchSet: 1, output: "new review"}); err != nil {
		t.Fatal(err)
	}
	if again := newReviewStore("claude", "", "", m.reviews.dir); again.byID[m.id].chat != nil {
		t.Fatal("chat kept after a new review")
	}
}
