// Package tui renders ReHook as a two-pane terminal UI built on
// github.com/charmbracelet/bubbletea for the event loop and lipgloss for the
// styling. The left pane is a scrollable list of captured webhooks; the right
// pane shows the selected payload (syntax-highlighted) and headers; a footer
// documents the keyboard controls.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Jackson2403/rehook/internal/model"
	"github.com/Jackson2403/rehook/internal/replay"
	"github.com/Jackson2403/rehook/internal/store"
)

// --- styling ---------------------------------------------------------------

// terminal style constants. Keeping these as package vars lets tests and the
// UI stay in sync without recomputing.
var (
	accent   = lipgloss.Color("#7B5CFF")
	accentHi = lipgloss.Color("#9C84FF")
	success  = lipgloss.Color("#2ECC71")
	warning  = lipgloss.Color("#F1C40F")
	danger   = lipgloss.Color("#E74C3C")
	muted    = lipgloss.Color("#5C6370")
	panel    = lipgloss.Color("#3B3F4A")
	panelBg  = lipgloss.Color("#20242C")

	bodyStyle = lipgloss.NewStyle().
			Background(lipgloss.Color("#16181D")).
			Foreground(lipgloss.Color("#D8DEE9"))
	panelStyle = lipgloss.NewStyle().
			Border(lipgloss.NormalBorder()).
			BorderForeground(panel).
			Background(panelBg).
			Padding(1)
	titleStyle = lipgloss.NewStyle().
			Foreground(accentHi).
			Bold(true)
	urlStyle = lipgloss.NewStyle().
			Foreground(success).
			Underline(true)
	listTitleStyle = lipgloss.NewStyle().
			Foreground(accentHi).
			Bold(true).
			Padding(0, 1)
	detailTitleStyle = lipgloss.NewStyle().
				Foreground(accentHi).
				Bold(true).
				Padding(0, 1)
	footerStyle = lipgloss.NewStyle().
			Background(lipgloss.Color("#2B2F3A")).
			Foreground(lipgloss.Color("#9DA7B3")).
			Padding(0, 1)
	statusMsgStyle = lipgloss.NewStyle().
			Foreground(muted)
)

// statusColor picks a color for an HTTP status code.
func statusColor(code int) lipgloss.Color {
	switch {
	case code == 0:
		return muted
	case code < 300:
		return success
	case code < 400:
		return warning
	default:
		return danger
	}
}

// formatTime renders a timestamp compactly.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return "--:--:--"
	}
	return t.Local().Format("15:04:05")
}

// --- messages --------------------------------------------------------------

// webhookArrived carries a newly captured webhook into the update loop.
type webhookArrivedMsg model.Webhook

// replayDoneMsg carries the result of an asynchronous replay back into the
// update loop, so the UI never blocks on the (up to 15s) outbound request.
type replayDoneMsg struct {
	webhookID int64
	result    replay.Result
}

// streamCmd drains the incoming channel and emits webhookArrivedMsg values.
func streamCmd(incoming <-chan model.Webhook) tea.Cmd {
	return func() tea.Msg {
		for {
			select {
			case w, ok := <-incoming:
				if !ok {
					return nil
				}
				return webhookArrivedMsg(w)
			default:
				// Yield if nothing ready; keep the frame responsive.
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
}

// replayCmd runs the replay for wh in a goroutine and returns the result as a
// replayDoneMsg. Replay can take up to the replayer's timeout, so it must not
// run synchronously inside the Bubble Tea update loop (which would freeze the
// UI).
func (m *Model) replayCmd(wh model.Webhook) tea.Cmd {
	return func() tea.Msg {
		return replayDoneMsg{webhookID: wh.ID, result: m.replayer.Replay(context.Background(), wh)}
	}
}

// --- model -----------------------------------------------------------------

// Model is the root Bubble Tea model for ReHook.
type Model struct {
	width  int
	height int

	url        string
	localPort  int
	replayBase string

	hooks  []model.Webhook // newest first
	cursor int

	// results holds the replay outcome for each webhook by ID (only IDs
	// that have been replayed this session). Rendered as a "Response"
	// section in the detail pane.
	results map[int64]replay.Result

	store    *store.Store
	replayer *replay.Replayer
	incoming <-chan model.Webhook

	help     bool
	quitting bool
	status   string // transient status line message
	err      error
}

// Options wires the TUI to the rest of ReHook.
type Options struct {
	Store      *store.Store
	Replayer   *replay.Replayer
	Incoming   <-chan model.Webhook
	PublicURL  string
	LocalPort  int
	ReplayBase string
}

// New builds a TUI model. It preloads the most recent webhooks from the store.
// store.List returns newest-first (ORDER BY id DESC), which matches the live
// order (new arrivals are prepended), so no reversal is performed here.
func New(opts Options) (*Model, error) {
	hooks, err := opts.Store.List(1000, 0)
	if err != nil {
		return nil, fmt.Errorf("load webhooks for TUI: %w", err)
	}

	return &Model{
		url:        opts.PublicURL,
		localPort:  opts.LocalPort,
		replayBase: opts.ReplayBase,
		hooks:      hooks,
		results:    make(map[int64]replay.Result),
		store:      opts.Store,
		replayer:   opts.Replayer,
		incoming:   opts.Incoming,
	}, nil
}

// Init starts the incoming-webhook watcher.
func (m *Model) Init() tea.Cmd {
	if m.incoming == nil {
		return nil
	}
	return streamCmd(m.incoming)
}

// --- update -----------------------------------------------------------------

// keyBinding matches a key press, mutating cursor/help/status. It returns a
// quit flag and, for keys that kick off async work (replay), an optional tea.Cmd
// (nil when no work is started).
func (m *Model) keyBinding(msg tea.KeyMsg) (quit bool, cmd tea.Cmd) {
	switch msg.String() {
	case "j", "down", "ctrl+n":
		if m.cursor < len(m.hooks)-1 {
			m.cursor++
		}
	case "k", "up", "ctrl+p":
		if m.cursor > 0 {
			m.cursor--
		}
	case "g":
		m.cursor = 0
	case "G":
		if len(m.hooks) > 0 {
			m.cursor = len(m.hooks) - 1
		}
	case "r", "enter":
		if len(m.hooks) > 0 {
			cmd = m.replayCmd(m.hooks[m.cursor])
		}
	case "?":
		m.help = !m.help
	case "q", "ctrl+c":
		m.quitting = true
		quit = true
	}
	return quit, cmd
}

// Update handles messages.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.KeyMsg:
		quit, cmd := m.keyBinding(msg)
		if quit {
			return m, tea.Quit
		}
		return m, cmd

	case replayDoneMsg:
		// Replay finished asynchronously: record the result and update the
		// status line. Nothing here blocks the UI.
		m.results[msg.webhookID] = msg.result
		if msg.result.Err != nil {
			m.status = fmt.Sprintf("replay #%d failed: %v", msg.webhookID, msg.result.Err)
		} else {
			m.status = fmt.Sprintf("replayed #%d %s -> %d in %s",
				msg.webhookID, msg.result.Method, msg.result.Status, msg.result.Duration)
		}
		return m, nil

	case webhookArrivedMsg:
		w := model.Webhook(msg)
		m.hooks = append([]model.Webhook{w}, m.hooks...)
		if len(m.hooks) > 2000 {
			m.hooks = m.hooks[:2000]
		}
		m.cursor = 0 // show the newest immediately
		return m, streamCmd(m.incoming)

	default:
		return m, nil
	}
}

// --- view ------------------------------------------------------------------

// View renders the full UI.
func (m *Model) View() string {
	if m.err != nil {
		return m.err.Error() + "\n"
	}

	if m.help {
		return m.header() + "\n\n" + m.helpPanel(m.width) + "\n" + m.footer()
	}

	listWidth := m.width / 3
	detailWidth := m.width - listWidth - 4
	if listWidth < 10 {
		listWidth = 10
	}
	if detailWidth < 10 {
		detailWidth = 10
	}
	contentHeight := m.height - 4
	if contentHeight < 3 {
		contentHeight = 3
	}

	listPane := m.renderList(listWidth, contentHeight)
	detailPane := m.renderDetail(detailWidth, contentHeight)

	return m.header() + "\n\n" +
		lipgloss.JoinHorizontal(lipgloss.Top, listPane, detailPane) + "\n" +
		m.footer()
}

// header renders the banner with the public URL and local port.
func (m *Model) header() string {
	url := m.url
	if url == "" {
		url = "tunnel not started"
	}
	return lipgloss.JoinHorizontal(lipgloss.Center,
		titleStyle.Render("ReHook"),
		"  "+urlStyle.Render(url),
		statusMsgStyle.Render(fmt.Sprintf("  \u2192 localhost:%d", m.localPort)),
	)
}

// renderList draws the left pane containing the scrollable webhook list.
//
// The list is implemented directly against the bubbletea `tea.Model` loop
// rather than via the upstream `github.com/charmbracelet/bubbles/list`
// component. Rationale: a webhook list is essentially a virtual scroll
// over a bounded history window (the in-memory store), so the
// component is small, the rendering format is highly specific
// (status pill + path + relative time + token indicator), and we'd
// otherwise still need a custom `ItemDelegate` — at which point the
// extra dependency buys very little. Keeping the hand-rolled version
// means the list logic (selection, scroll offset, filter) is in one
// place and easy to reason about during replays.
func (m *Model) renderList(width, height int) string {
	title := listTitleStyle.Render("Incoming")
	trigger := listTitleStyle.Render("j/k nav")

	rows := m.listRows(width, height-2)

	pane := panelStyle.
		Width(width).
		Height(height).
		Render(title + "\n" + trigger + "\n" + rows)
	return pane
}

// listRows renders the visible webhook rows, keeping the cursor visible.
func (m *Model) listRows(width, maxRows int) string {
	if len(m.hooks) == 0 {
		return mutedStyle.Render("  waiting for webhooks...")
	}

	// Visible window around the cursor.
	start := m.cursor - maxRows/2
	if start < 0 {
		start = 0
	}
	end := start + maxRows
	if end > len(m.hooks) {
		end = len(m.hooks)
		start = end - maxRows
		if start < 0 {
			start = 0
		}
	}

	var b strings.Builder
	for i := start; i < end; i++ {
		selected := i == m.cursor
		b.WriteString(m.renderRow(width, m.hooks[i], selected))
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// renderRow renders one list item, coloring the status and marking selection.
func (m *Model) renderRow(width int, w model.Webhook, selected bool) string {
	sc := statusColor(w.Status)
	code := fmt.Sprintf("%d", w.Status)
	if w.Status == 0 {
		code = "-"
	}
	status := lipgloss.NewStyle().Foreground(sc).Bold(true).Render(padRight(code, 4))
	method := lipgloss.NewStyle().Foreground(muted).Render(padRight(w.Method, 6))
	timeFmt := statusMsgStyle.Render(formatTime(w.ReceivedAt))
	src := truncate(w.ShortPath(), width-4)

	line := status + " " + method + src + "  " + timeFmt
	line = truncate(line, width-3)
	if selected {
		style := lipgloss.NewStyle().
			Background(accent).
			Foreground(lipgloss.Color("#FFFFFF")).
			Bold(true).
			Padding(0, 1)
		return style.Render(line)
	}
	return lipgloss.NewStyle().Padding(0, 1).Render(line)
}

// renderDetail draws the right pane: selected webhook headers + body.
func (m *Model) renderDetail(width, height int) string {
	title := detailTitleStyle.Render("Payload")

	selected, ok := m.selectedHook()
	if !ok {
		pane := panelStyle.Width(width).Height(height).
			Render(title + "\n" + mutedStyle.Render("  select a webhook to inspect"))
		return pane
	}

	body := m.renderBody(width-4, selected)
	headers := renderHeaders(width-4, selected.HeaderLines())
	resp := m.renderResponse(width-4, selected.ID)

	content := fmt.Sprintf("%s %s\n\n%s\n\n%s\n\n%s",
		methodStyle(selected.Method).Render(selected.Method+" "+selected.Path),
		statusMsgStyle.Render(formatTime(selected.ReceivedAt)),
		headers,
		body,
		resp,
	)

	pane := panelStyle.Width(width).Height(height).Render(title + "\n" + content)
	return pane
}

// renderResponse renders the replay result for the given webhook, if any:
// a "Response" section with status, duration, and (when non-empty) the
// syntax-highlighted response body from the dev target.
func (m *Model) renderResponse(width int, id int64) string {
	res, ok := m.results[id]
	if !ok {
		return mutedStyle.Render(sectionLabel("Response: press r to replay"))
	}
	var b strings.Builder
	b.WriteString(sectionLabel("Response") + "\n")
	if res.Err != nil {
		b.WriteString(lipgloss.NewStyle().Foreground(danger).Render("  replay failed: " + res.Err.Error()))
		return b.String()
	}
	code := fmt.Sprintf("%d", res.Status)
	sc := statusColor(res.Status)
	b.WriteString(lipgloss.NewStyle().Foreground(sc).Bold(true).Render("  "+code) + mutedStyle.Render(" in "+res.Duration.Round(time.Millisecond).String()))
	if res.Body == "" {
		b.WriteString("\n" + mutedStyle.Render("  (empty body)"))
		return b.String()
	}
	b.WriteString("\n")
	if err := syntaxHighlight(&b, res.Body, width); err != nil {
		// Fall back to plain rendering.
		writeLimited(&b, res.Body, width, 0)
	}
	return b.String()
}

// selectedHook returns the webhook under the cursor, if any.
func (m *Model) selectedHook() (model.Webhook, bool) {
	if m.cursor < 0 || m.cursor >= len(m.hooks) {
		return model.Webhook{}, false
	}
	return m.hooks[m.cursor], true
}

// renderBody syntax-highlights w.Body (falling back to raw lines when the JSON
// is not parseable) and truncates it to fit the pane.
func (m *Model) renderBody(width int, w model.Webhook) string {
	var b strings.Builder
	if err := syntaxHighlight(&b, w.Body, width); err != nil {
		// Fall back to plain rendering.
		writeLimited(&b, w.Body, width, 0)
	}
	return b.String()
}

// syntaxHighlight renders source as JSON with ANSI colors via chroma.
func syntaxHighlight(w *strings.Builder, source string, width int) error {
	lexer := lexers.Get("json")
	if lexer == nil {
		lexer = lexers.Fallback
	}
	style := styles.Get("monokai")
	if style == nil {
		style = styles.Fallback
	}
	formatter := formatters.Get("terminal256")
	if formatter == nil {
		formatter = formatters.Fallback
	}
	it, err := lexer.Tokenise(nil, source)
	if err != nil {
		return err
	}
	var buf strings.Builder
	if err := formatter.Format(&buf, style, it); err != nil {
		return err
	}
	writeLimited(w, buf.String(), width, 0)
	return nil
}

// renderHeaders pretty-prints header lines, truncating to width.
func renderHeaders(width int, lines []string) string {
	if len(lines) == 0 {
		return mutedStyle.Render("  (no headers)")
	}
	var b strings.Builder
	b.WriteString(sectionLabel("Headers") + "\n")
	for _, l := range lines {
		b.WriteString(truncate(l, width) + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func methodStyle(method string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(accentHi).Bold(true)
}

func sectionLabel(s string) string {
	return lipgloss.NewStyle().Foreground(muted).Italic(true).Render("  " + s)
}

// footer renders the control bar at the bottom of the screen.
func (m *Model) footer() string {
	help := "? help"
	if m.help {
		help = "? close help"
	}
	var status string
	if m.status != "" {
		status = statusMsgStyle.Render("  " + m.status)
	}
	return footerStyle.Render(padRight("j/k select · r replay · g/G top/bottom · q quit · "+help, 40) + status)
}

// helpPanel renders the key help overlay.
func (m *Model) helpPanel(width int) string {
	lines := []string{
		"  j / ↓     move down",
		"  k / ↑     move up",
		"  r / Enter replay the selected request (response shown in detail)",
		"  g / G     jump to top / bottom",
		"  ?         toggle this help",
		"  q / Ctrl+C quit",
		"",
		"  Replay target: " + m.replayBase,
	}
	if width < 3 {
		width = 40
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(accent).
		Padding(0, 2).
		Width(width - 4).
		Render(strings.Join(lines, "\n"))
	return box
}

// --- small helpers ---------------------------------------------------------

var mutedStyle = lipgloss.NewStyle().Foreground(muted)

// padRight pads s to n cells with spaces (does not truncate).
func padRight(s string, n int) string {
	for len(s) < n {
		s += " "
	}
	return s
}

// truncate cuts s to at most n display cells. It is lenient about wide chars.
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	if n <= 1 {
		return s[:1]
	}
	return string(runes[:n-1]) + "…"
}

// writeLimited writes up to maxLines lines, each clamped to width cells.
// maxLines <= 0 means no line cap.
func writeLimited(b *strings.Builder, s string, width, maxLines int) {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if maxLines > 0 && i >= maxLines {
			b.WriteString(mutedStyle.Render("  … (truncated)"))
			break
		}
		b.WriteString(truncate(ln, width))
		if i < len(lines)-1 {
			b.WriteString("\n")
		}
	}
}
