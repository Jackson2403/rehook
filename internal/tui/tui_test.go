package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Jackson2403/rehook/internal/model"
	"github.com/Jackson2403/rehook/internal/replay"
	"github.com/Jackson2403/rehook/internal/store"
)

func testModel(t *testing.T, seed ...model.Webhook) (*Model, *store.Store, chan model.Webhook) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	for i := range seed {
		if _, err := st.Insert(seed[i]); err != nil {
			t.Fatalf("seed insert: %v", err)
		}
	}
	ch := make(chan model.Webhook, 16)
	replayer := replay.New(replay.Options{Target: "http://127.0.0.1:1", Timeout: 0, Log: nil})
	m, err := New(Options{
		Store:      st,
		Replayer:   replayer,
		Incoming:   ch,
		PublicURL:  "https://abc123.loca.lt",
		LocalPort:  8080,
		ReplayBase: "http://localhost:8080",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m, st, ch
}

func sample() model.Webhook {
	w := model.Webhook{
		Method: "POST",
		Path:   "/stripe/webhook",
		Headers: map[string][]string{
			"Content-Type": {"application/json"},
			"X-Test":       {"1"},
		},
		Body:   `{"id":"evt_1","type":"checkout"}`,
		Status: 200,
	}
	return w
}

func TestNewLoadsExistingHooksNewestFirst(t *testing.T) {
	// Insert three webhooks oldest..newest; after reload the TUI must show
	// them newest-first (matching live behavior where arrivals prepend).
	// This guards the reversed-history regression where List's
	// newest-first order was incorrectly reversed.
	var w1, w2, w3 model.Webhook = sample(), sample(), sample()
	w1.Path = "/oldest"
	w2.Path = "/middle"
	w3.Path = "/newest"

	m, _, _ := testModel(t, w1, w2, w3)
	if len(m.hooks) != 3 {
		t.Fatalf("hooks = %d, want 3", len(m.hooks))
	}
	got := []string{m.hooks[0].Path, m.hooks[1].Path, m.hooks[2].Path}
	want := []string{"/newest", "/middle", "/oldest"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reload order = %v, want %v (newest first)", got, want)
		}
	}
}

func TestArrivalPrependNewest(t *testing.T) {
	m, _, _ := testModel(t, sample())

	newer := model.Webhook{Method: "GET", Path: "/new", Status: 201, Body: "x"}
	m2, cmd := m.Update(webhookArrivedMsg(newer))
	m = m2.(*Model)

	if len(m.hooks) != 2 {
		t.Fatalf("hooks = %d, want 2", len(m.hooks))
	}
	if m.hooks[0].Path != "/new" {
		t.Errorf("hooks[0] = %q, want newest first", m.hooks[0].Path)
	}
	if cmd == nil {
		t.Error("expected a continuation cmd to keep streaming")
	}
}

func TestKeyNavigation(t *testing.T) {
	m, _, _ := testModel(t, sample(), sample())

	// cursor starts at 0 (top). j moves down.
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	m = m2.(*Model)
	if m.cursor != 1 {
		t.Errorf("after j: cursor = %d, want 1", m.cursor)
	}

	m2, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
	m = m2.(*Model)
	if m.cursor != 0 {
		t.Errorf("after k: cursor = %d, want 0", m.cursor)
	}

	// At bottom, j is a no-op.
	m2, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	m = m2.(*Model)
	if m.cursor != len(m.hooks)-1 {
		t.Errorf("after G: cursor = %d, want %d", m.cursor, len(m.hooks)-1)
	}
	m2, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	m = m2.(*Model)
	if m.cursor != len(m.hooks)-1 {
		t.Errorf("j at bottom should clamp to last")
	}
}

func TestQuit(t *testing.T) {
	m, _, _ := testModel(t)
	m2, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	m = m2.(*Model)
	if !m.quitting {
		t.Error("expected quitting true after q")
	}
	if cmd == nil {
		t.Error("expected tea.Quit cmd")
	}
}

func TestViewRenders(t *testing.T) {
	m, _, _ := testModel(t, sample())
	m.width, m.height = 120, 30
	v := m.View()
	for _, want := range []string{"ReHook", "https://abc123.loca.lt", "Incoming", "Payload", "j/k"} {
		if !strings.Contains(v, want) {
			t.Errorf("view missing %q:\n%s", want, v)
		}
	}
}

func TestHelpToggle(t *testing.T) {
	m, _, _ := testModel(t, sample())
	m.width, m.height = 120, 30
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	m = m2.(*Model)
	if !m.help {
		t.Fatal("expected help true after ?")
	}
	if !strings.Contains(m.View(), "Replay target:") {
		t.Error("help view missing replay target")
	}
}

func TestReplaySelectedSetsStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(202)
		io.WriteString(w, `{"ok":true}`)
	}))
	defer ts.Close()

	m, _, _ := testModel(t)
	m.replayer = replay.New(replay.Options{Target: ts.URL})
	m.hooks = []model.Webhook{sample()}
	m.cursor = 0

	// Pressing "r" returns an (async) replay command rather than blocking.
	m2, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = m2.(*Model)
	if cmd == nil {
		t.Fatal("expected a replay command from pressing 'r'")
	}
	// Run the command to get the replayDoneMsg, then feed it back in.
	done, ok := cmd().(replayDoneMsg)
	if !ok {
		t.Fatalf("expected replayDoneMsg from replay command, got %T", done)
	}
	m2, _ = m.Update(done)
	m = m2.(*Model)

	if m.status == "" {
		t.Fatal("expected status message after replay completes")
	}
	if !strings.Contains(m.status, "202") {
		t.Errorf("status = %q, want success mention of 202", m.status)
	}
	// The replay result (status + body + duration) must be recorded for
	// inspection in the detail pane.
	res, ok := m.results[m.hooks[0].ID]
	if !ok {
		t.Fatal("expected replay result recorded for the selected webhook")
	}
	if res.Status != 202 {
		t.Errorf("replay status = %d, want 202", res.Status)
	}
	if res.Body != `{"ok":true}` {
		t.Errorf("replay body = %q, want %q", res.Body, `{"ok":true}`)
	}
	// Duration is intentionally NOT asserted to be > 0: for an in-process
	// loopback request it can legitimately round to 0ms, so asserting on it
	// would be flaky rather than checking any real guarantee. The status and
	// body are the meaningful invariants.
	_ = res.Duration
	// Rendering the detail pane must surface the recorded response
	// section with its status. (The body itself is passed through the
	// syntax highlighter, which interleaves ANSI codes, so we assert on
	// the section label + status rather than a raw body substring.)
	v := m.renderDetail(80, 40)
	if !strings.Contains(v, "Response") || !strings.Contains(v, "202") {
		t.Errorf("detail pane missing response section:\n%s", v)
	}
}

func TestSyntaxHighlight(t *testing.T) {
	var b strings.Builder
	if err := syntaxHighlight(&b, `{"a":1,"b":[true,null]}`, 80); err != nil {
		t.Fatalf("syntaxHighlight: %v", err)
	}
	if b.Len() == 0 {
		t.Error("expected non-empty highlighted output")
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("hello", 3); len([]rune(got)) != 3 {
		t.Errorf("truncate(hello,3) = %q (rune len %d), want 3", got, len([]rune(got)))
	}
	if got := truncate("hi", 10); got != "hi" {
		t.Errorf("truncate short should stay short, got %q", got)
	}
	// Very narrow width still produces a usable 1-char result.
	if got := truncate("hello", 1); len([]rune(got)) != 1 {
		t.Errorf("truncate(hello,1) = %q (rune len %d), want 1", got, len([]rune(got)))
	}
}
