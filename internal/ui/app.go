package ui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arnaudmorin/gorrit/internal/config"
	"github.com/arnaudmorin/gorrit/internal/gerrit"
)

type view int

const (
	viewList view = iota
	viewDetail
)

type selfLoadedMsg struct {
	account *gerrit.AccountInfo
	err     error
}

type Model struct {
	client      *gerrit.Client
	diffCommand string
	view        view
	reviews     *reviewStore
	list        listModel
	detail      detailModel
}

type Options struct {
	DiffCommand string
	Filters     []config.Filter
	BugURL      string
	Bots        []string
	IgnoreVotes []string

	ReviewName    string
	ReviewCommand string
	ReviewAsk     string
	ReviewDir     string
}

func New(client *gerrit.Client, opts Options) Model {
	reviews := newReviewStore(opts.ReviewName, opts.ReviewCommand, opts.ReviewAsk, opts.ReviewDir)
	list := newList(client, opts.Filters)
	list.reviews = reviews
	list.bots, list.ignoreVotes = opts.Bots, opts.IgnoreVotes
	detail := newDetail(client, opts.BugURL, opts.Bots)
	detail.reviews = reviews
	return Model{
		client:      client,
		diffCommand: opts.DiffCommand,
		reviews:     reviews,
		list:        list,
		detail:      detail,
	}
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.list.refresh()}
	if m.client.Authenticated() {
		client := m.client
		cmds = append(cmds, func() tea.Msg {
			acct, err := client.GetSelf(context.Background())
			return selfLoadedMsg{account: acct, err: err}
		})
	}
	return tea.Batch(cmds...)
}

// Update handles app-wide messages itself, delivers load results to the view
// that asked for them whether or not it is showing, and sends everything
// else (keys, mouse, resize) to the visible view.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.list.width, m.list.height = msg.Width, msg.Height
		m.detail.resize(msg.Width, msg.Height)
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "q":
			if m.view == viewList && !m.list.searching {
				return m, tea.Quit
			}
		}
	case selfLoadedMsg:
		if msg.err == nil && msg.account != nil {
			m.list.selfID = msg.account.AccountID
			m.detail.selfID = msg.account.AccountID
		}
		return m, nil
	case openChangeMsg:
		m.view = viewDetail
		return m, m.detail.open(msg.id)
	case closeDetailMsg:
		m.view = viewList
		return m, nil
	case starDoneMsg:
		m.list, cmd = m.list.Update(msg)
		m.detail, _ = m.detail.Update(msg)
		return m, cmd
	case openDiffMsg:
		m.setNotice(styleYellow.Render("preparing diff… "))
		return m, prepareDiff(m.client, msg.id, m.diffCommand)
	case diffReadyMsg:
		if msg.err != nil {
			m.setNotice(styleError.Render("diff: " + msg.err.Error() + " "))
			return m, nil
		}
		return m, tea.ExecProcess(msg.cmd, func(err error) tea.Msg {
			msg.cleanup()
			return diffDoneMsg{err: err}
		})
	case diffDoneMsg:
		m.setNotice("")
		var exit *exec.ExitError
		// git diff exits 1 when files differ, which is the normal case.
		if errors.As(msg.err, &exit) && exit.ExitCode() != 1 {
			m.setNotice(styleError.Render(fmt.Sprintf("diff viewer exited with %d ", exit.ExitCode())))
		}
		return m, nil
	case reviewRequestMsg:
		m.setNotice(styleYellow.Render(m.reviews.name + " is reviewing… "))
		cmd = m.reviews.start(m.client, msg.id)
		m.detail.refreshReview(msg.id)
		return m, cmd
	case reviewTickMsg:
		m.reviews.frame++
		if !m.reviews.running() {
			m.reviews.ticking = false
			return m, nil
		}
		m.detail.refreshReview("")
		return m, reviewTick()
	case reviewDoneMsg:
		notice := styleGreen.Render(fmt.Sprintf("%s review of %s done ", m.reviews.name, changeNumber(msg.id)))
		if msg.err != nil {
			notice = styleError.Render(fmt.Sprintf("%s review of %s failed ", m.reviews.name, changeNumber(msg.id)))
		}
		if err := m.reviews.finish(msg); err != nil {
			notice = styleError.Render("saving review: " + err.Error() + " ")
		}
		m.setNotice(notice)
		m.detail.refreshReview(msg.id)
		return m, nil
	case askDoneMsg:
		notice := styleGreen.Render(m.reviews.name + " answered ")
		if msg.err != nil {
			notice = styleError.Render(m.reviews.name + " could not answer ")
		}
		if err := m.reviews.finishAsk(msg); err != nil {
			notice = styleError.Render("saving answer: " + err.Error() + " ")
		}
		m.setNotice(notice)
		m.detail.refreshReview(msg.id)
		return m, nil
	case listLoadedMsg, moreLoadedMsg, chainsLoadedMsg, completionsMsg:
		m.list, cmd = m.list.Update(msg)
		return m, cmd
	case detailLoadedMsg, patchLoadedMsg, replySentMsg, downloadDoneMsg, voteSubmitMsg:
		m.detail, cmd = m.detail.Update(msg)
		return m, cmd
	}

	switch m.view {
	case viewList:
		m.list, cmd = m.list.Update(msg)
	case viewDetail:
		m.detail, cmd = m.detail.Update(msg)
	}
	return m, cmd
}

func (m *Model) setNotice(s string) {
	m.list.notice = s
	m.detail.notice = s
}

func (m Model) View() string {
	if m.view == viewDetail {
		return m.detail.View()
	}
	return m.list.View()
}

func openBrowser(url string) tea.Cmd {
	return func() tea.Msg {
		_ = exec.Command("xdg-open", url).Start()
		return nil
	}
}

func changeNumber(id string) string {
	return id[strings.LastIndexByte(id, '~')+1:]
}
