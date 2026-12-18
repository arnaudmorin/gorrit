package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/arnaudmorin/gorrit/internal/gerrit"
)

// lineAnchor is a comment position: a line of a file on one side of the diff.
type lineAnchor struct {
	path string
	side string // REVISION or PARENT
	line int    // 0 for a file-level comment
}

func threadAnchor(t thread) lineAnchor {
	root := t.root()
	side := root.Side
	if side == "" {
		side = "REVISION"
	}
	return lineAnchor{path: t.path, side: side, line: root.Line}
}

func (a lineAnchor) String() string {
	switch {
	case a.line == 0:
		return a.path + " (file comment)"
	case a.side == "PARENT":
		return fmt.Sprintf("%s old line %d", a.path, a.line)
	}
	return fmt.Sprintf("%s line %d", a.path, a.line)
}

type diffRender struct {
	content  string
	threadAt map[int]lineSpan   // thread index → content lines
	anchors  map[int]lineAnchor // content line → comment target
	lines    []int              // content lines that take the cursor, in order
	noteAt   map[int]lineSpan   // note index → content lines
	noteLine map[int]int        // note index → content line of the diff line it is on
}

func diffScopeLabel(patchSet, base int) string {
	if base > 0 {
		return fmt.Sprintf("patch set %d against patch set %d", patchSet, base)
	}
	return fmt.Sprintf("patch set %d", patchSet)
}

// diffIntro is the commit subject, patch set details and body of the
// current revision.
func diffIntro(change *gerrit.ChangeInfo, base, width int) string {
	rev := change.CurrentRevisionInfo()
	if rev == nil || rev.Commit == nil {
		return ""
	}
	short := change.CurrentRevision
	if len(short) > 10 {
		short = short[:10]
	}
	meta := styleMuted.Render(fmt.Sprintf("%s · %s · %s · %s", diffScopeLabel(rev.Number, base), short, rev.Commit.Author.Name, ageText(rev.Created.Time)))
	out := wrap(lipgloss.NewStyle().Bold(true).Render(rev.Commit.Subject), width) + "\n" + meta + "\n"
	_, body, _ := strings.Cut(rev.Commit.Message, "\n")
	if body = strings.Trim(body, "\n"); strings.TrimSpace(body) != "" {
		out += "\n" + quote(body, width)
	}
	return out
}

// renderDiff writes the commit intro and the unified diff of the current
// patch set with the threads of that patch set inlined under their lines.
// Against an older patch set base, the old side belongs to that patch set and
// takes no comments. Review notes go under their new-side line. cursor is the
// content line to highlight.
func renderDiff(files []diffFile, ts []thread, notes reviewNotes, change *gerrit.ChangeInfo, width, selected, selectedNote, patchSet, base, cursor int) diffRender {
	w := &lineWriter{}
	if intro := diffIntro(change, base, width); intro != "" {
		w.writeln(strings.TrimRight(intro, "\n") + "\n")
	}
	positions := map[int]lineSpan{}
	out := diffRender{threadAt: positions, anchors: map[int]lineAnchor{}, noteAt: map[int]lineSpan{}, noteLine: map[int]int{}}
	mark := func(a lineAnchor) {
		out.anchors[w.lines] = a
		out.lines = append(out.lines, w.lines)
	}
	byAnchor := map[lineAnchor][]int{}
	byPath := map[string][]int{}
	placed := map[int]bool{}
	for i, t := range ts {
		if t.root().PatchSet != patchSet {
			continue
		}
		byPath[t.path] = append(byPath[t.path], i)
		if t.root().Line > 0 {
			byAnchor[threadAnchor(t)] = append(byAnchor[threadAnchor(t)], i)
		}
	}
	notesAt := map[lineAnchor][]int{}
	notesByPath := map[string][]int{}
	var strayNotes []int
	for i, n := range notes.items {
		path := matchPath(files, n.path)
		if path == "" {
			strayNotes = append(strayNotes, i)
			continue
		}
		a := lineAnchor{path, "REVISION", n.line}
		if n.asked {
			a.side = n.side
		}
		notesByPath[path] = append(notesByPath[path], i)
		notesAt[a] = append(notesAt[a], i)
	}
	placedNotes := map[int]bool{}
	emitNotes := func(idx []int, line int) {
		for _, i := range idx {
			if !placedNotes[i] {
				placedNotes[i] = true
				if line >= 0 {
					out.noteLine[i] = line
				}
				start := w.lines
				renderNote(w, notes, i, matchPath(files, notes.items[i].path) == "", i == selectedNote, width)
				out.noteAt[i] = lineSpan{start, w.lines}
			}
		}
	}
	emit := func(idx []int) {
		for _, i := range idx {
			if placed[i] {
				continue
			}
			placed[i] = true
			start := w.lines
			renderThread(w, ts[i], i == selected, change, width, false)
			positions[i] = lineSpan{start, w.lines}
		}
	}

	older := 0
	for _, t := range ts {
		if t.root().PatchSet != patchSet {
			older++
		}
	}
	if older > 0 {
		w.writeln(styleMuted.Render(fmt.Sprintf("  %d threads on older patch sets are only listed on the summary page", older)))
	}
	if idx := byPath["/PATCHSET_LEVEL"]; len(idx) > 0 {
		w.writeln(rule("Patch set comments", width))
		emit(idx)
		w.writeln("")
	}

	gutterWidth := 13
	for _, f := range files {
		name := f.path
		if f.status == "R" {
			name = styleMuted.Render(f.oldPath+" → ") + f.path
		}
		mark(lineAnchor{path: f.path})
		header := rule(fileStatus(f.status)+" "+name, width)
		if w.lines == cursor {
			header = styleAccent.Render("▌") + header
		}
		at := w.lines
		w.writeln(header)
		emitNotes(notesAt[lineAnchor{path: f.path}], at)
		for _, i := range byPath[f.path] {
			if ts[i].root().Line == 0 {
				emit([]int{i})
			}
		}
		if f.binary {
			w.writeln(styleMuted.Render("  binary file"))
		}
		for _, l := range f.lines {
			switch l.kind {
			case '@':
				w.writeln(styleAccent.Render(ansi.Truncate(l.text, width, "…")))
				continue
			case 'm':
				w.writeln(styleMuted.Render(l.text))
				continue
			}
			oldNum, newNum := "     ", "     "
			if l.old > 0 {
				oldNum = fmt.Sprintf("%5d", l.old)
			}
			if l.new > 0 {
				newNum = fmt.Sprintf("%5d", l.new)
			}
			switch {
			case l.kind == '-' && base > 0:
			case l.kind == '-':
				mark(lineAnchor{path: f.path, side: "PARENT", line: l.old})
			default:
				mark(lineAnchor{path: f.path, side: "REVISION", line: l.new})
			}
			sel := w.lines == cursor
			st := func(base lipgloss.Style) lipgloss.Style { return onRow(base, sel) }
			text := ansi.Truncate(expandTabs(l.text), max(width-gutterWidth, 10), "…")
			var line string
			switch l.kind {
			case '+':
				line = st(styleMuted).Render(oldNum+" "+newNum) + st(styleGreen).Render(" +"+text)
			case '-':
				line = st(styleMuted).Render(oldNum+" "+newNum) + st(styleRed).Render(" -"+text)
			default:
				line = st(styleMuted).Render(oldNum+" "+newNum+"  ") + st(styleText).Render(text)
			}
			if sel {
				if fill := width - ansi.StringWidth(line); fill > 0 {
					line += st(lipgloss.NewStyle()).Render(strings.Repeat(" ", fill))
				}
			}
			at := w.lines
			w.writeln(line)
			if l.new > 0 {
				emit(byAnchor[lineAnchor{f.path, "REVISION", l.new}])
				emitNotes(notesAt[lineAnchor{f.path, "REVISION", l.new}], at)
			}
			if l.old > 0 && base == 0 {
				emit(byAnchor[lineAnchor{f.path, "PARENT", l.old}])
				emitNotes(notesAt[lineAnchor{f.path, "PARENT", l.old}], at)
			}
		}
		var leftover []int
		for _, i := range byPath[f.path] {
			if !placed[i] {
				leftover = append(leftover, i)
			}
		}
		if len(leftover) > 0 {
			w.writeln(styleMuted.Render("  comments outside the diff context:"))
			emit(leftover)
		}
		leftover = leftover[:0]
		for _, i := range notesByPath[f.path] {
			if !placedNotes[i] {
				leftover = append(leftover, i)
			}
		}
		if len(leftover) > 0 {
			w.writeln(styleMuted.Render("  " + notes.name + " notes outside the diff context:"))
			emitNotes(leftover, -1)
		}
		w.writeln("")
	}
	for i := range ts {
		if ts[i].root().PatchSet == patchSet && !placed[i] && !strings.HasPrefix(ts[i].path, "/") {
			w.writeln(rule("Comments on files not in this diff", width))
			break
		}
	}
	for i := range ts {
		if ts[i].root().PatchSet == patchSet && !placed[i] {
			w.writeln("  " + styleAccent.Bold(true).Render(displayPath(ts[i].path)))
			emit([]int{i})
		}
	}
	if len(strayNotes) > 0 {
		w.writeln(rule(notes.name+" notes on files not in this diff", width))
		emitNotes(strayNotes, -1)
	}
	out.content = w.String()
	return out
}

// matchPath finds the diff file a review note names, allowing the note to
// give only the end of the path.
func matchPath(files []diffFile, path string) string {
	for _, f := range files {
		if f.path == path {
			return f.path
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f.path, "/"+path) {
			return f.path
		}
	}
	return ""
}

// renderNote draws note i of a review and the follow-ups asked on it.
func renderNote(w *lineWriter, notes reviewNotes, i int, withPath, selected bool, width int) {
	n, name := notes.items[i], notes.name
	where := fmt.Sprintf("L%d", n.line)
	if n.side == "PARENT" {
		where = "old " + where
	}
	if withPath {
		where = fmt.Sprintf("%s:%d", n.path, n.line)
	}
	if n.line == 0 {
		where = "file"
	}
	use := "u use as my comment"
	if n.asked {
		where = "your question on " + where
		use = "u use the answer as my comment"
	}
	gutter, hint := "  ", ""
	if selected {
		gutter, hint = styleAccent.Render("▌ "), styleMuted.Render("  c ask "+name+" · "+use)
	}
	w.writeln(gutter + styleBot.Render("✦ "+name) + styleMuted.Render(" · "+where) + hint)
	body := func(text string, style lipgloss.Style) {
		for _, line := range strings.Split(text, "\n") {
			for _, wrapped := range strings.Split(wrap(line, width-6), "\n") {
				w.writeln(styleBot.Render("    │ ") + style.Render(wrapped))
			}
		}
	}
	if !n.asked {
		body(n.text, lipgloss.NewStyle())
	}
	for _, e := range notes.chat[i] {
		w.writeln(styleBot.Render("    │"))
		w.writeln(styleBot.Render("    │ ") + styleAccent.Bold(true).Render("you ›"))
		body(e.Question, styleMuted)
		w.writeln(styleBot.Render("    │ ") + styleBot.Bold(true).Render(name+" ›"))
		switch e.State {
		case reviewRunning:
			w.writeln(styleBot.Render("    │ ") + styleYellow.Render(notes.spinner+" thinking…"))
		case reviewFailed:
			body(e.Answer, styleRed)
		default:
			body(e.Answer, lipgloss.NewStyle())
		}
	}
}
