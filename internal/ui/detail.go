package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arnaudmorin/gorrit/internal/gerrit"
)

var detailOptions = []string{"CURRENT_REVISION", "CURRENT_COMMIT", "CURRENT_FILES", "DOWNLOAD_COMMANDS", "SUBMIT_REQUIREMENTS", "SUBMITTABLE", "STAR"}

type detailLoadedMsg struct {
	id       string
	change   *gerrit.ChangeInfo
	comments map[string][]gerrit.CommentInfo
	err      error
}

type patchLoadedMsg struct {
	id    string
	base  int
	files []diffFile
	err   error
}

type replySentMsg struct {
	id  string
	err error
}

type closeDetailMsg struct{}

type page int

const (
	pageSummary page = iota
	pageDiff
)

type detailModel struct {
	client   *gerrit.Client
	bugURL   string
	bots     []string
	selfID   int
	id       string
	change   *gerrit.ChangeInfo
	threads  []thread
	threadAt map[int]lineSpan // thread index → content lines
	selected int              // selected thread, -1 for none
	loading  bool
	err      error
	notice   string
	viewport viewport.Model
	width    int
	height   int

	page        page
	files       []diffFile
	diffs       map[int][]diffFile // by base patch set, 0 for the parent
	diffBase    int
	diffPos     int // index into diffLines
	diffLines   []int
	diffAnchors map[int]lineAnchor
	noteAt      map[int]lineSpan
	noteLine    map[int]int
	note        int // selected review note, -1 for none

	showAutomated bool
	reviews       *reviewStore
	download      downloadModel
	vote          voteModel

	composing   bool
	composeKind composeKind
	replyTo     thread      // composeReply
	commentAt   lineAnchor  // composeComment
	askNote     int         // composeAsk
	askAt       *lineAnchor // composeAsk on a line, not a review note
	askCode     string
	unresolved  bool
	sending     bool
	compose     textarea.Model
}

func newDetail(client *gerrit.Client, bugURL string, bots []string) detailModel {
	ta := textarea.New()
	ta.Prompt = "│ "
	ta.ShowLineNumbers = false
	ta.SetHeight(composeHeight - 2)
	ta.CharLimit = 0
	return detailModel{client: client, bugURL: bugURL, bots: bots, viewport: viewport.New(0, 0), selected: -1, note: -1, compose: ta, reviews: defaultReviewStore()}
}

func (m *detailModel) open(id string) tea.Cmd {
	m.id = id
	m.change = nil
	m.threads = nil
	m.selected = -1
	m.note = -1
	m.page = pageSummary
	m.files = nil
	m.diffs = nil
	m.diffBase = 0
	m.composing = false
	m.viewport.GotoTop()
	return m.load()
}

func (m *detailModel) load() tea.Cmd {
	m.loading = true
	m.err = nil
	client, id := m.client, m.id
	return func() tea.Msg {
		change, err := client.GetChangeDetail(context.Background(), id, detailOptions...)
		if err != nil {
			return detailLoadedMsg{id: id, err: err}
		}
		comments, err := client.ListComments(context.Background(), id)
		return detailLoadedMsg{id: id, change: change, comments: comments, err: err}
	}
}

func (m *detailModel) loadPatch(base int) tea.Cmd {
	m.loading = true
	client, id := m.client, m.id
	return func() tea.Msg {
		if base > 0 {
			files, err := loadInterdiff(context.Background(), client, id, base)
			return patchLoadedMsg{id: id, base: base, files: files, err: err}
		}
		raw, err := client.GetPatch(context.Background(), id, gerrit.RevisionCurrent)
		if err != nil {
			return patchLoadedMsg{id: id, err: err}
		}
		return patchLoadedMsg{id: id, files: parsePatch(raw)}
	}
}

// diffSteps lists what ] walks through after the summary: the patch set
// against its parent, then against each older patch set, newest first.
func (m detailModel) diffSteps() []int {
	steps := []int{0}
	for ps := m.change.CurrentRevisionNumber - 1; ps >= 1; ps-- {
		steps = append(steps, ps)
	}
	return steps
}

func (m *detailModel) stepDiff(dir int) tea.Cmd {
	if m.change == nil {
		return nil
	}
	steps := m.diffSteps()
	pos := -1
	if m.page == pageDiff {
		pos = slices.Index(steps, m.diffBase)
	}
	pos += dir
	switch {
	case pos < 0:
		if m.page == pageDiff {
			m.showPage(pageSummary)
		}
		return nil
	case pos >= len(steps):
		return nil
	}
	base := steps[pos]
	if files, ok := m.diffs[base]; ok {
		m.showDiff(base, files)
		return nil
	}
	return m.loadPatch(base)
}

func (m *detailModel) showDiff(base int, files []diffFile) {
	m.diffBase = base
	m.files = files
	m.showPage(pageDiff)
}

// review posts a review on the change and reports back with replySentMsg.
func (m detailModel) review(rev string, input gerrit.ReviewInput) tea.Cmd {
	client, id := m.client, m.id
	return func() tea.Msg {
		err := client.SetReview(context.Background(), id, rev, input)
		return replySentMsg{id: id, err: err}
	}
}

func (m *detailModel) resize(width, height int) {
	m.width = width
	m.height = height
	m.compose.SetWidth(width - 2)
	m.layout()
	m.refreshContent()
}

func (m *detailModel) layout() {
	m.viewport.Width = m.width
	h := m.height - 2
	if m.composing {
		h -= composeHeight
	}
	m.viewport.Height = max(h, 1)
}

func (m *detailModel) refreshContent() {
	if m.change == nil {
		return
	}
	var content string
	switch m.page {
	case pageDiff:
		cursor := -1
		if m.diffPos >= 0 && m.diffPos < len(m.diffLines) {
			cursor = m.diffLines[m.diffPos]
		}
		r := renderDiff(m.files, m.threads, m.notes(), m.change, m.width, m.selected, m.note, m.change.CurrentRevisionNumber, m.diffBase, cursor)
		content, m.threadAt, m.diffAnchors, m.diffLines = r.content, r.threadAt, r.anchors, r.lines
		m.noteAt, m.noteLine = r.noteAt, r.noteLine
		if m.diffPos >= len(m.diffLines) {
			m.diffPos = max(len(m.diffLines)-1, 0)
		}
	default:
		m.noteAt, m.noteLine, m.note = nil, nil, -1
		content, m.threadAt = renderChange(m.change, m.threads, m.width, renderOpts{selected: m.selected, showAutomated: m.showAutomated, bugURL: m.bugURL, bots: m.bots,
			review: m.reviews.section(m.id, m.change.CurrentRevisionNumber, m.width)})
	}
	m.viewport.SetContent(content)
}

// visibleThreads lists the thread indexes reachable on the current page.
func (m detailModel) visibleThreads() []int {
	var out []int
	for i := range m.threads {
		if m.page == pageDiff && m.threads[i].root().PatchSet != m.change.CurrentRevisionNumber {
			continue
		}
		out = append(out, i)
	}
	return out
}

// moveThread selects the next (+1) or previous (-1) visible thread.
func (m *detailModel) moveThread(step int) {
	visible := m.visibleThreads()
	if len(visible) == 0 {
		return
	}
	pos := -1
	for i, idx := range visible {
		if idx == m.selected {
			pos = i
		}
	}
	if pos < 0 {
		pos = 0
	} else {
		pos = min(max(pos+step, 0), len(visible)-1)
	}
	m.selected = visible[pos]
	m.note = -1
	m.refreshContent()
	m.scrollToSelected()
}

func (m *detailModel) scrollToSelected() {
	span, ok := m.threadAt[m.selected]
	if !ok {
		return
	}
	line := span.start
	if line < m.viewport.YOffset || line >= m.viewport.YOffset+m.viewport.Height {
		m.viewport.SetYOffset(max(line-2, 0))
	}
}

func (m *detailModel) showPage(p page) {
	m.page = p
	m.viewport.GotoTop()
	m.diffPos = 0
	m.refreshContent()
	m.scrollToSelected()
}

// moveLine moves the diff cursor and drops any thread selection so that
// "c" comments on the line rather than replying.
func (m *detailModel) moveLine(step int) {
	if len(m.diffLines) == 0 {
		return
	}
	m.diffPos = min(max(m.diffPos+step, 0), len(m.diffLines)-1)
	m.selected, m.note = -1, -1
	m.refreshContent()
	line := m.diffLines[m.diffPos]
	switch {
	case m.diffPos == 0 && line < m.viewport.Height-1:
		m.viewport.SetYOffset(0)
	case line < m.viewport.YOffset+2:
		m.viewport.SetYOffset(max(line-2, 0))
	case line >= m.viewport.YOffset+m.viewport.Height-1:
		m.viewport.SetYOffset(line - m.viewport.Height + 2)
	}
}

// moveLineBy moves the diff cursor to the commentable line nearest to the
// current one plus delta content lines, used for paging.
func (m *detailModel) moveLineBy(delta int) {
	if len(m.diffLines) == 0 {
		return
	}
	target := m.diffLines[m.diffPos] + delta
	pos := m.diffPos
	if delta > 0 {
		for pos < len(m.diffLines)-1 && m.diffLines[pos] < target {
			pos++
		}
	} else {
		for pos > 0 && m.diffLines[pos] > target {
			pos--
		}
	}
	m.moveLine(pos - m.diffPos)
}

func (m detailModel) cursorAnchor() *lineAnchor {
	if m.page != pageDiff || m.diffPos < 0 || m.diffPos >= len(m.diffLines) {
		return nil
	}
	a, ok := m.diffAnchors[m.diffLines[m.diffPos]]
	if !ok {
		return nil
	}
	return &a
}

func (m detailModel) notes() reviewNotes {
	return m.reviews.notes(m.id, m.change.CurrentRevisionNumber)
}

// noteToUse is the selected review note, else the first one on the cursor
// line.
func (m detailModel) noteToUse() int {
	if _, ok := m.noteAt[m.note]; ok {
		return m.note
	}
	if m.page != pageDiff || m.diffPos >= len(m.diffLines) {
		return -1
	}
	best := -1
	for i, l := range m.noteLine {
		if l == m.diffLines[m.diffPos] && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

// useNote opens a new comment on the note's line, prefilled with its text.
func (m detailModel) useNote() (detailModel, tea.Cmd) {
	i := m.noteToUse()
	if i < 0 {
		return m, nil
	}
	line, ok := m.noteLine[i]
	if !ok {
		m.notice = styleMuted.Render("this note is not on a diff line ")
		return m, nil
	}
	text := m.notes().items[i].text
	if m.notes().items[i].asked {
		text = ""
		for _, e := range m.notes().chat[i] {
			if e.State == reviewDone {
				text = e.Answer
			}
		}
	}
	return m.startNewComment(m.diffAnchors[line], text)
}

// askAboutNote opens the composer for a question on the selected note, else the
// one on the cursor line, else on the cursor line itself.
func (m detailModel) askAboutNote() (detailModel, tea.Cmd) {
	if i := m.noteToUse(); i >= 0 {
		return m.startAsk(i)
	}
	if a := m.cursorAnchor(); a != nil {
		return m.startAskLine(*a, m.lineText(*a))
	}
	return m, nil
}

// lineText is the code on the diff line of a.
func (m detailModel) lineText(a lineAnchor) string {
	for _, f := range m.files {
		if f.path != a.path {
			continue
		}
		for _, l := range f.lines {
			if (a.side == "PARENT" && l.kind == '-' && l.old == a.line) || (a.side == "REVISION" && l.kind != '-' && l.new == a.line) {
				return l.text
			}
		}
	}
	return ""
}

// scrollToNote brings the end of the selected note into view, where the
// latest answer is.
func (m *detailModel) scrollToNote() {
	span, ok := m.noteAt[m.note]
	if !ok {
		return
	}
	if span.end > m.viewport.YOffset+m.viewport.Height {
		m.viewport.SetYOffset(max(span.end-m.viewport.Height, span.start-2, 0))
	} else if span.start < m.viewport.YOffset {
		m.viewport.SetYOffset(max(span.start-2, 0))
	}
}

func (m detailModel) selectedThread() *thread {
	if m.selected < 0 || m.selected >= len(m.threads) {
		return nil
	}
	return &m.threads[m.selected]
}

func (m detailModel) Update(msg tea.Msg) (detailModel, tea.Cmd) {
	switch msg := msg.(type) {
	case detailLoadedMsg:
		if msg.id != m.id {
			return m, nil
		}
		m.loading = false
		m.err = msg.err
		if msg.err == nil {
			if m.change != nil && m.change.CurrentRevision != msg.change.CurrentRevision {
				m.diffs = nil
			}
			m.change = msg.change
			m.threads = threads(msg.comments)
			if m.selected >= len(m.threads) {
				m.selected = len(m.threads) - 1
			}
			m.refreshContent()
		}
		return m, nil
	case patchLoadedMsg:
		if msg.id != m.id {
			return m, nil
		}
		m.loading = false
		if msg.err != nil {
			m.notice = styleError.Render("patch: " + msg.err.Error() + " ")
			return m, nil
		}
		if m.diffs == nil {
			m.diffs = map[int][]diffFile{}
		}
		m.diffs[msg.base] = msg.files
		m.showDiff(msg.base, msg.files)
		return m, nil
	case replySentMsg:
		if msg.id != m.id {
			return m, nil
		}
		m.sending = false
		if msg.err != nil {
			m.notice = styleError.Render("post failed: " + msg.err.Error() + " ")
			return m, nil
		}
		m.notice = styleGreen.Render("posted ")
		m.closeComposer()
		m.diffs = nil
		return m, m.load()
	case downloadDoneMsg:
		m.notice = msg.notice
		return m, nil
	case starDoneMsg:
		if msg.err != nil {
			m.notice = styleError.Render("star: " + msg.err.Error() + " ")
		} else if m.change != nil && msg.id == m.id {
			m.change.Starred = msg.starred
			m.refreshContent()
		}
		return m, nil
	case voteSubmitMsg:
		m.sending = true
		m.notice = styleYellow.Render("posting vote… ")
		return m, m.review(gerrit.RevisionCurrent, gerrit.ReviewInput{Labels: msg.labels, Message: msg.message})
	case tea.KeyMsg:
		return m.updateKey(msg)
	case tea.MouseMsg:
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			m.click(msg.Y - 1 + m.viewport.YOffset)
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.viewport, cmd = m.viewport.Update(msg)
	return m, cmd
}

// click selects the thread, review note or diff line at a content line.
func (m *detailModel) click(line int) {
	if m.change == nil || m.composing || m.download.open || m.vote.open ||
		line < m.viewport.YOffset || line >= m.viewport.YOffset+m.viewport.Height {
		return
	}
	for i, span := range m.threadAt {
		if line >= span.start && line < span.end {
			m.selected, m.note = i, -1
			m.refreshContent()
			return
		}
	}
	for i, span := range m.noteAt {
		if line >= span.start && line < span.end {
			m.selected, m.note = -1, i
			m.refreshContent()
			return
		}
	}
	if m.page != pageDiff {
		return
	}
	for pos, l := range m.diffLines {
		if l == line {
			m.diffPos = pos
			m.selected, m.note = -1, -1
			m.refreshContent()
			return
		}
	}
}

func (m detailModel) updateKey(msg tea.KeyMsg) (detailModel, tea.Cmd) {
	var cmd tea.Cmd
	switch {
	case m.composing:
		return m.updateCompose(msg)
	case m.download.open:
		m.download, cmd = m.download.Update(msg)
		return m, cmd
	case m.vote.open:
		m.vote, cmd = m.vote.Update(msg)
		return m, cmd
	}
	switch msg.String() {
	case "v":
		if m.change == nil {
			return m, nil
		}
		if !m.client.Authenticated() {
			m.notice = styleError.Render("voting needs a username and token ")
			return m, nil
		}
		m.vote = newVote(m.change, m.selfID)
		m.vote.message.Width = min(m.width-20, 80)
		return m, nil
	case "D":
		if m.change != nil {
			if rev := m.change.CurrentRevisionInfo(); rev != nil {
				m.download = newDownload(rev.Fetch)
			}
		}
		return m, nil
	case "esc", "backspace", "h", "q":
		if m.page == pageDiff {
			m.showPage(pageSummary)
			return m, nil
		}
		return m, func() tea.Msg { return closeDetailMsg{} }
	case "]":
		return m, m.stepDiff(1)
	case "[":
		return m, m.stepDiff(-1)
	case "n":
		m.moveThread(1)
		return m, nil
	case "N":
		m.moveThread(-1)
		return m, nil
	case "j", "down":
		if m.page == pageDiff {
			m.moveLine(1)
			return m, nil
		}
	case "k", "up":
		if m.page == pageDiff {
			m.moveLine(-1)
			return m, nil
		}
	case "pgdown", "ctrl+f":
		if m.page == pageDiff {
			m.moveLineBy(m.viewport.Height)
			return m, nil
		}
	case "pgup", "ctrl+b":
		if m.page == pageDiff {
			m.moveLineBy(-m.viewport.Height)
			return m, nil
		}
	case "ctrl+d":
		if m.page == pageDiff {
			m.moveLineBy(m.viewport.Height / 2)
			return m, nil
		}
	case "ctrl+u":
		if m.page == pageDiff {
			m.moveLineBy(-m.viewport.Height / 2)
			return m, nil
		}
	case "c":
		if _, ok := m.noteAt[m.note]; ok && m.page == pageDiff {
			return m.startAsk(m.note)
		}
		if t := m.selectedThread(); t != nil {
			return m.startReply("", t.unresolved())
		}
		if a := m.cursorAnchor(); a != nil {
			return m.startNewComment(*a, "")
		}
	case "u":
		if m.page == pageDiff {
			return m.useNote()
		}
	case "A":
		if m.page == pageDiff {
			return m.askAboutNote()
		}
	case "x":
		return m.startReply("Done", false)
	case "m":
		return m.startMessage()
	case "*":
		if m.change != nil && m.client.Authenticated() {
			return m, toggleStar(m.client, m.id, !m.change.Starred)
		}
	case "b":
		if refs := changeBugs(m.change); len(refs) > 0 {
			return m, openBrowser(bugURL(m.bugURL, refs[0].id))
		}
		m.notice = styleMuted.Render("no bug referenced ")
		return m, nil
	case "t":
		m.showAutomated = !m.showAutomated
		m.refreshContent()
		return m, nil
	case "d":
		id := m.id
		return m, func() tea.Msg { return openDiffMsg{id: id} }
	case "a":
		id := m.id
		return m, func() tea.Msg { return reviewRequestMsg{id: id} }
	case "r":
		return m, m.load()
	case "o":
		if m.change != nil {
			return m, openBrowser(m.client.ChangeURL(m.change.Project, m.change.Number))
		}
	case "g":
		m.viewport.GotoTop()
		if m.page == pageDiff {
			m.moveLine(-len(m.diffLines))
		}
	case "G":
		m.viewport.GotoBottom()
		if m.page == pageDiff {
			m.moveLine(len(m.diffLines))
		}
	}
	m.viewport, cmd = m.viewport.Update(msg)
	return m, cmd
}

func (m detailModel) View() string {
	var b strings.Builder
	title := "change " + m.id
	if m.change != nil {
		title = fmt.Sprintf("%s · change %d", m.change.Project, m.change.Number)
		if m.page == pageDiff {
			title += " · " + diffScopeLabel(m.change.CurrentRevisionNumber, m.diffBase)
		}
	}
	left := styleLogo.Render("gorrit") + styleBar.Render(" ") + styleBarMuted.Render(title)
	right := m.notice
	if m.loading {
		right = styleBar.Foreground(cYellow).Render("loading… ")
	}
	b.WriteString(bar(left, right, m.width) + "\n")
	switch {
	case m.err != nil:
		b.WriteString(styleError.Render(" ✘ " + m.err.Error()))
		b.WriteString(strings.Repeat("\n", max(m.viewport.Height-1, 0)))
	case m.download.open:
		b.WriteString(lipgloss.Place(m.width, m.viewport.Height, lipgloss.Center, lipgloss.Center, m.download.View(m.width)))
	case m.vote.open:
		b.WriteString(lipgloss.Place(m.width, m.viewport.Height, lipgloss.Center, lipgloss.Center, m.vote.View(m.width)))
	default:
		b.WriteString(m.viewport.View())
	}
	b.WriteString("\n")
	if m.composing {
		b.WriteString(m.composeView() + "\n")
		if m.composeKind == composeAsk {
			b.WriteString(hints(m.width, keyHint{"ctrl+s", "ask " + m.reviews.name}, keyHint{"esc", "cancel"}))
		} else if m.composeKind == composeMessage {
			b.WriteString(hints(m.width, keyHint{"ctrl+s", "send"}, keyHint{"esc", "cancel"}))
		} else {
			b.WriteString(hints(m.width, keyHint{"ctrl+s", "send"}, keyHint{"ctrl+u", "toggle resolved"}, keyHint{"esc", "cancel"}))
		}
		return b.String()
	}
	var keys string
	if m.page == pageDiff {
		items := []keyHint{{"j/k", "line"}}
		_, noteSelected := m.noteAt[m.note]
		switch {
		case m.selectedThread() != nil:
			items = append(items, keyHint{"c", "reply"}, keyHint{"x", "done"})
		case !noteSelected:
			items = append(items, keyHint{"c", "comment"})
		}
		if m.noteToUse() >= 0 {
			items = append(items, keyHint{"A", "ask " + m.reviews.name}, keyHint{"u", "use " + m.reviews.name + " note"})
		} else if m.cursorAnchor() != nil {
			items = append(items, keyHint{"A", "ask " + m.reviews.name + " about the line"})
		}
		if len(m.visibleThreads()) > 0 {
			items = append(items, keyHint{"n/N", "threads"})
		}
		if m.change != nil && m.change.CurrentRevisionNumber > 1 {
			items = append(items, keyHint{"[/]", "patch sets"})
		} else {
			items = append(items, keyHint{"[", "summary"})
		}
		items = append(items, keyHint{"d", "external diff"}, keyHint{"a", m.reviews.name + " review"}, keyHint{"esc", "summary"})
		keys = hints(0, items...)
	} else {
		items := []keyHint{{"j/k", "scroll"}, {"]", "diff"}}
		if len(m.threads) > 0 {
			items = append(items, keyHint{"n/N", "threads"})
		}
		if m.selectedThread() != nil {
			items = append(items, keyHint{"c", "reply"}, keyHint{"x", "done"})
		}
		items = append(items,
			keyHint{"m", "message"}, keyHint{"v", "vote"}, keyHint{"*", "star"}, keyHint{"t", "bots"},
			keyHint{"d", "external diff"}, keyHint{"a", m.reviews.name + " review"}, keyHint{"D", "download"}, keyHint{"o", "browser"}, keyHint{"b", "bug"},
			keyHint{"r", "refresh"}, keyHint{"esc", "back"})
		keys = hints(0, items...)
	}
	b.WriteString(bar(keys, styleBarMuted.Render(fmt.Sprintf("%3.0f%% ", m.viewport.ScrollPercent()*100)), m.width))
	return b.String()
}

// refreshReview redraws the page when the review of id changed, or, with an
// empty id, the summary to move the spinner of a running review.
func (m *detailModel) refreshReview(id string) {
	r := m.reviews.byID[m.id]
	if m.change == nil || r == nil {
		return
	}
	if id == m.id || id == "" && (m.page == pageSummary && r.state == reviewRunning || m.page == pageDiff && r.askingAny()) {
		m.refreshContent()
	}
}
