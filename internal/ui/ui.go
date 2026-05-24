// Package ui renders an interactive, docker-compose-style progress display
// for executing a set of plan.Actions in parallel.
package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/MatthiasGrandl/quadlet-up/internal/plan"
	"github.com/MatthiasGrandl/quadlet-up/internal/systemd"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type stepStatus int

const (
	statusPending stepStatus = iota
	statusRunning
	statusDone
	statusFailed
	statusSkipped
)

type step struct {
	action     plan.Action
	status     stepStatus
	err        error
	started    time.Time
	ended      time.Time
	failureLog []string // populated post-fail with recent journal context
}

// Result summarises an applied run for callers to inspect post-Run.
type Result struct {
	Failures []FailedStep
}

// FailedStep describes a single failed action.
type FailedStep struct {
	Action plan.Action
	Err    error
}

// HasFailures returns true when any step finished in a failed state.
func (r Result) HasFailures() bool { return len(r.Failures) > 0 }

// Options controls Run's execution behaviour.
type Options struct {
	// Concurrency caps the number of in-flight systemctl invocations.
	// Compose-style "everything at once" is what most users want; we put a
	// modest default so a 200-unit machine doesn't fork 200 systemctl's at
	// once. 1 = strictly sequential.
	Concurrency int
}

// Phase ordering: stops drain first (so a removed unit's resources free up
// before a re-creation needs them), then starts/restarts run together. Skips
// are display-only and never executed.
type phaseKind int

const (
	phaseInitial phaseKind = iota
	phaseStops
	phaseActive
	phaseDone
)

type model struct {
	ctx    context.Context
	client *systemd.Client

	steps       []step
	concurrency int
	stopEnd     int // index of first non-stop step
	activeEnd   int // index of first skipped step
	nextIdx     int // next step in current phase to dispatch
	inflight    int
	phase       phaseKind

	spinner   spinner.Model
	reloaded  bool
	reloadErr error
	finished  bool
	width     int

	// per-running-step latest journal line
	journalLine   map[int]string
	journalCh     map[int]<-chan string
	journalCancel map[int]context.CancelFunc

	// in-flight fetchFailureLog Cmds. We defer the final tea.Quit until
	// they've all reported back so the journal context for failures isn't
	// dropped on the floor.
	pendingFailureLogs int

	result Result
}

// messages
type reloadDoneMsg struct{ err error }

type stepDoneMsg struct {
	idx int
	err error
}

type journalLineMsg struct {
	idx  int
	line string
}

type journalClosedMsg struct{ idx int }

type failureLogMsg struct {
	idx   int
	lines []string
}

type allDoneMsg struct{}

// Run executes the plan with an interactive UI and returns once the program exits.
func Run(ctx context.Context, client *systemd.Client, actions []plan.Action, opts Options) (Result, error) {
	if opts.Concurrency < 1 {
		opts.Concurrency = 1
	}

	steps := make([]step, len(actions))
	var stopCount, skipCount int
	for i, a := range actions {
		steps[i] = step{action: a, status: statusPending}
		switch a.Kind {
		case plan.ActionStop:
			stopCount++
		case plan.ActionSkip:
			steps[i].status = statusSkipped
			skipCount++
		}
	}

	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))

	m := &model{
		ctx:           ctx,
		client:        client,
		steps:         steps,
		concurrency:   opts.Concurrency,
		stopEnd:       stopCount,
		activeEnd:     len(actions) - skipCount,
		spinner:       sp,
		phase:         phaseInitial,
		journalLine:   map[int]string{},
		journalCh:     map[int]<-chan string{},
		journalCancel: map[int]context.CancelFunc{},
	}

	final, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if err != nil {
		return Result{}, err
	}
	if mm, ok := final.(*model); ok {
		return mm.result, nil
	}
	return Result{}, nil
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(m.spinner.Tick, m.runDaemonReload())
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil

	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "q":
			m.cancelAllJournals()
			return m, tea.Quit
		}
		return m, nil

	case reloadDoneMsg:
		m.reloaded = true
		m.reloadErr = msg.err
		if msg.err != nil {
			m.finished = true
			m.result.Failures = append(m.result.Failures, FailedStep{
				Action: plan.Action{Unit: "systemd"}, Err: msg.err,
			})
			return m, tea.Quit
		}
		m.phase = phaseStops
		return m, m.dispatchMore()

	case stepDoneMsg:
		return m, m.handleStepDone(msg)

	case journalLineMsg:
		// Only surface lines for steps that are still running. Once a step
		// completes we cancel its tail context, but a buffered line may still
		// arrive — drop it rather than show stale text.
		if m.steps[msg.idx].status == statusRunning {
			m.journalLine[msg.idx] = msg.line
		}
		if ch, ok := m.journalCh[msg.idx]; ok {
			return m, m.readNextLine(msg.idx, ch)
		}
		return m, nil

	case journalClosedMsg:
		delete(m.journalLine, msg.idx)
		delete(m.journalCh, msg.idx)
		delete(m.journalCancel, msg.idx)
		return m, nil

	case failureLogMsg:
		m.steps[msg.idx].failureLog = msg.lines
		m.pendingFailureLogs--
		if m.phase == phaseDone && m.pendingFailureLogs == 0 {
			return m, func() tea.Msg { return allDoneMsg{} }
		}
		return m, nil

	case allDoneMsg:
		m.finished = true
		return m, tea.Quit

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *model) handleStepDone(msg stepDoneMsg) tea.Cmd {
	s := &m.steps[msg.idx]
	s.ended = time.Now()
	var extra tea.Cmd
	if msg.err != nil {
		s.status = statusFailed
		s.err = msg.err
		m.result.Failures = append(m.result.Failures, FailedStep{Action: s.action, Err: msg.err})
		// Fetch recent journal entries asynchronously so the user sees the
		// actual cause inline. systemctl's own error message is often empty.
		m.pendingFailureLogs++
		extra = m.fetchFailureLog(msg.idx)
	} else {
		s.status = statusDone
	}
	if cancel, ok := m.journalCancel[msg.idx]; ok {
		cancel()
		// Channel will close shortly and emit journalClosedMsg, which deletes
		// the cancel/ch/line entries.
	}
	m.inflight--
	if extra != nil {
		return tea.Batch(extra, m.dispatchMore())
	}
	return m.dispatchMore()
}

// fetchFailureLog asks journalctl for the last few lines of the failed unit
// since this step started, with a short timeout so a slow journal can't
// stall overall completion.
func (m *model) fetchFailureLog(idx int) tea.Cmd {
	s := m.steps[idx]
	unit := s.action.Unit
	since := s.started
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 3*time.Second)
		defer cancel()
		lines, err := m.client.Recent(ctx, unit, since, 12)
		if err != nil {
			return failureLogMsg{idx: idx, lines: []string{
				"(could not read journal: " + err.Error() + ")",
			}}
		}
		if len(lines) == 0 {
			return failureLogMsg{idx: idx, lines: []string{
				"(journal empty — try: journalctl -xeu " + unit + ")",
			}}
		}
		return failureLogMsg{idx: idx, lines: lines}
	}
}

// dispatchMore starts as many pending steps as concurrency allows, then
// transitions phases when the current one is exhausted.
func (m *model) dispatchMore() tea.Cmd {
	var cmds []tea.Cmd

	for {
		end := m.phaseEnd()
		if m.inflight >= m.concurrency {
			break
		}
		if m.nextIdx < end {
			cmds = append(cmds, m.startStep(m.nextIdx))
			m.nextIdx++
			m.inflight++
			continue
		}
		// phase queue exhausted; can we advance?
		if m.inflight > 0 {
			break // wait for in-flight steps in this phase to finish
		}
		if !m.advancePhase() {
			// All phases done. Hold the final Quit until any pending
			// failure-log fetches have reported back, otherwise the
			// journal context renders briefly and then gets swallowed
			// by tea.Quit.
			if m.pendingFailureLogs == 0 {
				cmds = append(cmds, func() tea.Msg { return allDoneMsg{} })
			}
			break
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *model) phaseEnd() int {
	switch m.phase {
	case phaseStops:
		return m.stopEnd
	case phaseActive:
		return m.activeEnd
	}
	return 0
}

func (m *model) advancePhase() bool {
	switch m.phase {
	case phaseStops:
		m.phase = phaseActive
		// nextIdx already at stopEnd, which is start of active range
		return true
	case phaseActive:
		m.phase = phaseDone
		return false
	}
	return false
}

func (m *model) startStep(idx int) tea.Cmd {
	s := &m.steps[idx]
	s.status = statusRunning
	s.started = time.Now()

	jctx, jcancel := context.WithCancel(m.ctx)
	ch, err := m.client.Tail(jctx, s.action.Unit)
	if err != nil {
		// Journal tail failed (rare — journalctl missing, permissions). Carry
		// on without status lines rather than aborting the whole apply.
		jcancel()
		return m.runStep(idx)
	}
	m.journalCancel[idx] = jcancel
	m.journalCh[idx] = ch

	return tea.Batch(m.runStep(idx), m.readNextLine(idx, ch))
}

func (m *model) cancelAllJournals() {
	for _, cancel := range m.journalCancel {
		cancel()
	}
}

func (m *model) runDaemonReload() tea.Cmd {
	return func() tea.Msg {
		err := m.client.DaemonReload(m.ctx)
		return reloadDoneMsg{err: err}
	}
}

func (m *model) runStep(idx int) tea.Cmd {
	a := m.steps[idx].action
	return func() tea.Msg {
		var err error
		switch a.Kind {
		case plan.ActionStart:
			err = m.client.Start(m.ctx, a.Unit)
		case plan.ActionRestart:
			err = m.client.Restart(m.ctx, a.Unit)
		case plan.ActionStop:
			err = m.client.Stop(m.ctx, a.Unit)
		}
		return stepDoneMsg{idx: idx, err: err}
	}
}

func (m *model) readNextLine(idx int, ch <-chan string) tea.Cmd {
	return func() tea.Msg {
		line, ok := <-ch
		if !ok {
			return journalClosedMsg{idx: idx}
		}
		return journalLineMsg{idx: idx, line: line}
	}
}

var (
	stylePending  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleRunning  = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))
	styleDone     = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	styleFailed   = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	styleSkipped  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleHeader   = lipgloss.NewStyle().Foreground(lipgloss.Color("14")).Bold(true)
	styleVerb     = lipgloss.NewStyle().Bold(true)
	styleReason   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleErrText  = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	styleDuration = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleJournal  = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true)
)

func (m *model) View() tea.View {
	var b strings.Builder

	b.WriteString(styleHeader.Render("quadlet-up"))
	b.WriteString("\n\n")

	// daemon-reload row
	switch {
	case !m.reloaded:
		fmt.Fprintf(&b, " %s %s daemon-reload\n", m.spinner.View(), styleVerb.Render("reload"))
	case m.reloadErr != nil:
		fmt.Fprintf(&b, " %s %s daemon-reload — %s\n",
			styleFailed.Render("✗"), styleVerb.Render("reload"),
			styleErrText.Render(m.reloadErr.Error()))
	default:
		fmt.Fprintf(&b, " %s %s daemon-reload\n",
			styleDone.Render("✓"), styleVerb.Render("reload"))
	}

	for i := range m.steps {
		b.WriteString(m.renderStep(i))
		b.WriteString("\n")
	}

	if m.finished {
		var done, failed, skipped int
		for _, s := range m.steps {
			switch s.status {
			case statusDone:
				done++
			case statusFailed:
				failed++
			case statusSkipped:
				skipped++
			}
		}
		b.WriteString("\n")
		switch {
		case failed > 0 && done > 0:
			fmt.Fprintf(&b, "%s %d ok, %s %d failed, %s %d unchanged\n",
				styleDone.Render("✓"), done,
				styleFailed.Render("✗"), failed,
				styleSkipped.Render("∘"), skipped)
		case failed > 0:
			fmt.Fprintf(&b, "%s %d failed, %s %d unchanged\n",
				styleFailed.Render("✗"), failed,
				styleSkipped.Render("∘"), skipped)
		default:
			fmt.Fprintf(&b, "%s done — %d ok, %d unchanged\n",
				styleDone.Render("✓"), done, skipped)
		}
	}

	return tea.NewView(b.String())
}

func (m *model) renderStep(idx int) string {
	s := m.steps[idx]
	verb := s.action.Kind.String()
	unit := s.action.Unit
	suffix := ""
	if s.action.Reason != "" {
		suffix = " " + styleReason.Render("("+s.action.Reason+")")
	}

	var line string
	switch s.status {
	case statusPending:
		line = fmt.Sprintf(" %s %s %s%s",
			stylePending.Render("·"),
			stylePending.Render(verb),
			stylePending.Render(unit), suffix)
	case statusRunning:
		elapsed := time.Since(s.started).Round(100 * time.Millisecond)
		line = fmt.Sprintf(" %s %s %s%s %s",
			m.spinner.View(),
			styleRunning.Render(verb),
			styleRunning.Render(unit), suffix,
			styleDuration.Render("("+elapsed.String()+")"))
		if jl := m.journalLine[idx]; jl != "" {
			line += "\n     " + styleJournal.Render(m.truncate(jl))
		}
	case statusDone:
		line = fmt.Sprintf(" %s %s %s%s %s",
			styleDone.Render("✓"),
			styleVerb.Render(verb),
			unit, suffix,
			styleDuration.Render(durationOf(s)))
	case statusFailed:
		errMsg := errOneLine(s.err)
		if errMsg == "" {
			errMsg = "(no error text from systemctl)"
		}
		line = fmt.Sprintf(" %s %s %s%s — %s",
			styleFailed.Render("✗"),
			styleVerb.Render(verb),
			unit, suffix,
			styleErrText.Render(errMsg))
		for _, lg := range s.failureLog {
			line += "\n     " + styleJournal.Render(m.truncate(lg))
		}
	case statusSkipped:
		line = fmt.Sprintf(" %s %s %s",
			styleSkipped.Render("∘"),
			styleSkipped.Render(verb),
			styleSkipped.Render(unit))
	}
	return line
}

// truncate clamps a journal line to terminal width minus indent. We pad a few
// extra chars for the indent + style escapes.
func (m *model) truncate(s string) string {
	w := m.width
	if w <= 0 {
		w = 100
	}
	max := w - 6
	if max < 20 {
		max = 20
	}
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

func durationOf(s step) string {
	if s.started.IsZero() || s.ended.IsZero() {
		return ""
	}
	d := s.ended.Sub(s.started).Round(10 * time.Millisecond)
	return "(" + d.String() + ")"
}

func errOneLine(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i] + "…"
	}
	return msg
}
