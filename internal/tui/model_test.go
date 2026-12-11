package tui

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ehsanaghajouei/agents-session-manager/internal/config"
	"github.com/ehsanaghajouei/agents-session-manager/internal/host"
	"github.com/ehsanaghajouei/agents-session-manager/internal/idset"
	"github.com/ehsanaghajouei/agents-session-manager/internal/manager"
	"github.com/ehsanaghajouei/agents-session-manager/internal/names"
	"github.com/ehsanaghajouei/agents-session-manager/internal/provider"
	"github.com/ehsanaghajouei/agents-session-manager/internal/tmux"
)

// noTmux behaves like a host without a running tmux server.
type noTmux struct{}

func (noTmux) Name() string  { return "local" }
func (noTmux) IsLocal() bool { return true }
func (noTmux) Run(context.Context, io.Reader, string, ...string) ([]byte, error) {
	return nil, &host.RunError{Cmd: "tmux", Err: errors.New("exit status 1"), Stderr: "no server running on /tmp/tmux-1000/default"}
}
func (noTmux) Interactive(name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }

type stubProv struct{ sessions []provider.Session }

func (stubProv) Name() string { return "claude" }
func (p stubProv) Discover(context.Context, host.Executor) ([]provider.Session, error) {
	return p.sessions, nil
}
func (stubProv) Load(context.Context, host.Executor, provider.Session, int) (provider.Transcript, error) {
	return provider.Transcript{Messages: []provider.Message{{Role: provider.RoleUser, Text: "hello"}}}, nil
}
func (stubProv) Running(context.Context, host.Executor) (map[string]provider.Process, error) {
	return map[string]provider.Process{"b": {PID: 42, SessionID: "b", Status: "busy"}}, nil
}
func (stubProv) ResumeCmd(s provider.Session) []string { return []string{"claude", "--resume", s.ID} }
func (stubProv) NewCmd(id string) []string             { return []string{"claude", "--session-id", id} }

func newTestModel(t *testing.T, width, height int) *Model {
	t.Helper()
	sessions := []provider.Session{
		{ID: "a", Host: "local", Title: "Deploy the API", CWD: "/srv/infra", Messages: 2, CostUSD: 0.5, HasCost: true, LastActive: testNow.Add(-2 * time.Hour)},
		{ID: "b", Host: "local", Title: "Fix login bug", CWD: "/srv/web", Messages: 2, CostUSD: 3, HasCost: true, LastActive: testNow.Add(-time.Minute * 5)},
		{ID: "c", Host: "local", Title: "Write docs", CWD: "/srv/web", Messages: 2, LastActive: testNow.Add(-72 * time.Hour)},
	}
	mgr := manager.New(noTmux{}, stubProv{sessions}, tmux.New(noTmux{}, ""), "cc-")
	m := New(Options{Manager: mgr, Config: config.Default()})
	m.now = func() time.Time { return testNow }
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	snap, err := mgr.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.Update(scanMsg{snap: snap})
	return m
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		default:
			r := []rune(k)[0]
			msg = tea.KeyPressMsg{Code: r, Text: k}
		}
		m.Update(msg)
	}
}

// titles returns the session titles in list order.
func titles(m *Model) []string {
	var out []string
	for _, r := range m.rows {
		if r.item >= 0 {
			out = append(out, m.items[r.item].Session.Title)
		}
	}
	return out
}

func TestOpenCodeEventRefreshAndProviderSwitch(t *testing.T) {
	m := newTestModel(t, 120, 30)
	m.openCodeChanges = make(chan struct{})
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		return manager.Snapshot{Items: []manager.Item{{Session: provider.Session{ID: "ses_a", Title: "Updated"}}}}, nil
	}
	m.Update(openCodeChangesMsg{})
	if m.openCodeChangePending {
		t.Fatal("OpenCode event affected Claude view")
	}
	m.provider = openCodeView
	m.Update(openCodeChangesMsg{})
	if !m.openCodeChangePending {
		t.Fatal("event did not schedule a refresh")
	}
	m.Update(openCodeChangesMsg{})
	_, scan := m.Update(openCodeChangesDueMsg{})
	if scan == nil {
		t.Fatal("event did not initiate a scan")
	}
	m.Update(scan())
	if len(m.items) != 1 || m.items[0].Session.Title != "Updated" {
		t.Fatal("updated title was not displayed")
	}
	m.Update(openCodeChangesMsg{})
	m.provider = claudeView
	_, cmd := m.Update(openCodeChangesDueMsg{})
	if cmd != nil {
		t.Fatal("stale OpenCode event refreshed Claude")
	}
}

func TestOpenCodeEventDuringScanQueuesRescan(t *testing.T) {
	m := newTestModel(t, 120, 30)
	m.provider = openCodeView
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) { return manager.Snapshot{}, nil }
	first := m.scan()
	m.Update(openCodeChangesDueMsg{})
	if !m.rescan {
		t.Fatal("event during scan did not queue a rescan")
	}
	_, next := m.Update(first())
	if next == nil || m.scanCancel[openCodeView] == nil {
		t.Fatal("queued rescan did not start")
	}
	m.scanCancel[openCodeView]()
}

func TestViewFitsTerminal(t *testing.T) {
	for _, size := range [][2]int{{160, 40}, {120, 30}, {99, 24}, {60, 12}} {
		m := newTestModel(t, size[0], size[1])
		for _, mode := range []func(){func() {}, func() { press(m, "?") }, func() { press(m, "/", "x") }} {
			mode()
			lines := strings.Split(m.render(), "\n")
			if len(lines) != size[1] {
				t.Errorf("%dx%d: %d lines", size[0], size[1], len(lines))
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%dx%d: line %d is %d wide: %q", size[0], size[1], i, w, l)
				}
			}
		}
	}
}

func TestListAndPreview(t *testing.T) {
	m := newTestModel(t, 140, 30)
	if got := strings.Join(titles(m), ","); got != "Fix login bug,Deploy the API,Write docs" {
		t.Errorf("order by activity = %s", got)
	}
	out := m.render()
	// Session b has a process but no tmux session, so it is external.
	for _, want := range []string{"▲ external", "○ saved", "$3.00", "live tmux pane · tab: transcript", "pid 42", "outside tmux"} {
		if !strings.Contains(out, want) {
			t.Errorf("view lacks %q", want)
		}
	}

	press(m, "?")
	if help := m.render(); !strings.Contains(help, "C-b d") || !strings.Contains(help, "return to asm") {
		t.Error("help lacks the detach hint")
	}
	press(m, "q") // any key closes help

	if narrow := newTestModel(t, 90, 30).render(); strings.Contains(narrow, "transcript ·") {
		t.Error("preview shown on a narrow terminal")
	}
}

func TestSwitchProvider(t *testing.T) {
	m := newTestModel(t, 140, 30)
	dir := t.TempDir()
	prefs := &m.preferences[claudeView]
	var err error
	prefs.Names, err = names.Load(filepath.Join(dir, "names.json"))
	if err != nil {
		t.Fatal(err)
	}
	prefs.Hidden, err = idset.Load(filepath.Join(dir, "hidden.json"), "hidden")
	if err != nil {
		t.Fatal(err)
	}
	if err := prefs.Names.Set("local", "b", "Claude alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := prefs.Hidden.Toggle("local", "b"); err != nil {
		t.Fatal(err)
	}
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		s := provider.Session{ID: "b", Host: "local", Title: "OpenCode fixture"}
		return manager.Snapshot{Items: []manager.Item{{Session: s}}}, nil
	}

	m.live = false
	claudePreview := m.loadTranscript(m.selected().Session, m.transcriptKey(*m.selected()))
	claudeScan := m.scan()
	_, openCodeScan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if m.provider != openCodeView || m.selected() != nil || m.status != "" {
		t.Fatalf("switch did not reset the view: provider=%v selected=%+v status=%q", m.provider, m.selected(), m.status)
	}
	m.Update(openCodeScan())
	m.Update(claudePreview())
	m.Update(captureMsg{providerSeq: 0, id: "b", text: "stale pane"})
	lateScan := claudeScan().(scanMsg)
	lateScan.err = errors.New("late Claude error")
	m.Update(lateScan)
	if got := strings.Join(titles(m), ","); got != "OpenCode fixture" {
		t.Fatalf("OpenCode rows = %q", got)
	}
	if m.status != "" || len(m.transcripts) != 0 || len(m.captured) != 0 {
		t.Fatalf("stale Claude result applied: status=%q transcripts=%v captured=%v", m.status, m.transcripts, m.captured)
	}
	out := ansi.Strip(m.render())
	for _, text := range []string{"OpenCode sessions", " transcript ", "switch provider"} {
		if !strings.Contains(out, text) {
			t.Errorf("OpenCode view lacks %q", text)
		}
	}
	for _, text := range []string{"Claude alias", "resume/attach", "new session", "0 running"} {
		if strings.Contains(out, text) {
			t.Errorf("OpenCode view contains %q", text)
		}
	}
	for _, k := range []string{"enter", "n", "D", "x", "Y", "E", "I"} {
		press(m, k)
		if m.dialog != nil || m.pendingActions != 0 || !strings.Contains(m.status, "unavailable for OpenCode") {
			t.Fatalf("%s was not blocked in OpenCode: status=%q", k, m.status)
		}
	}
	_, scanBack := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m.Update(scanBack())
	if it := m.selected(); it == nil || it.Session.ID == "b" {
		t.Fatalf("switching back did not restore Claude preferences: %+v", it)
	}
}

func TestOpenCodePreferencesWithSameSessionID(t *testing.T) {
	m := newTestModel(t, 140, 30)
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		s := provider.Session{Provider: "opencode", Host: "local", ID: "b", Title: "OpenCode fixture"}
		return manager.Snapshot{Items: []manager.Item{{Session: s}}}, nil
	}
	dir := t.TempDir()
	for view, path := range []string{dir, filepath.Join(dir, "opencode")} {
		pins, err := idset.Load(filepath.Join(path, "pins.json"), "pins")
		if err != nil {
			t.Fatal(err)
		}
		aliases, err := names.Load(filepath.Join(path, "names.json"))
		if err != nil {
			t.Fatal(err)
		}
		hidden, err := idset.Load(filepath.Join(path, "hidden.json"), "hidden")
		if err != nil {
			t.Fatal(err)
		}
		m.preferences[view] = Preferences{Pins: pins, Names: aliases, Hidden: hidden}
	}
	claude := m.preferences[claudeView]
	if err := claude.Names.Set("local", "b", "Claude alias"); err != nil {
		t.Fatal(err)
	}

	switchView := func() {
		t.Helper()
		_, scan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
		m.Update(scan())
	}
	switchView()
	press(m, "P", "R")
	if m.dialog == nil || m.dialog.input.Value() != "OpenCode fixture" {
		t.Fatal("rename did not start with the OpenCode title")
	}
	m.dialog.input.SetValue("OpenCode alias")
	press(m, "enter", "H")
	if m.dialog == nil || m.selected() == nil {
		t.Fatal("hide did not ask for confirmation")
	}
	press(m, "y")
	if m.selected() != nil {
		t.Fatal("hidden session is still visible")
	}
	press(m, "U")
	if it := m.selected(); it == nil || !m.isHidden(*it) || !m.isPinned(*it) || it.Title() != "OpenCode alias" {
		t.Fatalf("OpenCode preferences not applied: %+v", it)
	}
	switchView()
	if it := m.selected(); it == nil || it.Title() != "Claude alias" || m.isPinned(*it) || m.isHidden(*it) || m.showHidden[claudeView] {
		t.Fatalf("OpenCode preferences leaked into Claude: %+v", it)
	}
	switchView()
	press(m, "H", "y")
	if it := m.selected(); it == nil || m.isHidden(*it) || !m.isPinned(*it) {
		t.Fatalf("unhide did not restore the OpenCode session: %+v", it)
	}
}

func TestSwitchBackBeforeScanFinishes(t *testing.T) {
	m := newTestModel(t, 140, 30)
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		return manager.Snapshot{}, errors.New("OpenCode service unavailable")
	}
	claudeScan := m.scan()
	_, openCodeScan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m.Update(openCodeScan())
	if !strings.Contains(m.status, "OpenCode scan failed") {
		t.Fatalf("OpenCode error not surfaced: %q", m.status)
	}
	_, waiting := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if waiting != nil || m.status != "" {
		t.Fatalf("switch back did not clear the OpenCode error or wait for Claude: %q", m.status)
	}
	_, retry := m.Update(claudeScan())
	if retry == nil || m.loaded {
		t.Fatal("an old scan should start a fresh scan instead of applying results")
	}
	m.Update(retry())
	if !m.loaded || len(titles(m)) != 3 {
		t.Fatal("the fresh Claude scan did not populate the list")
	}
}

func TestOpenCodeResumeDoesNotOfferToStopProcess(t *testing.T) {
	m := newTestModel(t, 140, 30)
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		return manager.Snapshot{Items: []manager.Item{{Session: provider.Session{ID: "ses_selected"}}}}, nil
	}
	m.openCodeResume = func(_ context.Context, s provider.Session) (*exec.Cmd, error) {
		if s.ID != "ses_selected" {
			t.Fatalf("resume was called for %q", s.ID)
		}
		return nil, errors.New("the session is active outside its managed tmux session")
	}
	_, scan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m.Update(scan())
	if !strings.Contains(ansi.Strip(m.render()), "resume/attach") {
		t.Fatal("OpenCode resume is missing from help")
	}
	_, batch := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	press(m, "v", "enter")
	if m.provider != openCodeView || m.pendingActions != 1 {
		t.Fatal("resume was duplicated or provider changed while it was pending")
	}
	// The first command is the status timer; run only the resume.
	m.Update(batch().(tea.BatchMsg)[1]())
	if m.dialog != nil || m.pendingActions != 0 || !strings.Contains(m.status, "active outside") {
		t.Fatalf("blocked resume: dialog=%+v, status=%q, pending=%d", m.dialog, m.status, m.pendingActions)
	}
}

func TestOpenCodeNewSavedSessionOnLaunchFailure(t *testing.T) {
	m := newTestModel(t, 140, 30)
	project := filepath.Join(t.TempDir(), "chosen project")
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		return manager.Snapshot{Items: []manager.Item{{Session: provider.Session{ID: "ses_old", CWD: project}}}}, nil
	}
	m.openCodeNew = func(_ context.Context, dir string) (string, *exec.Cmd, error) {
		if dir != project {
			t.Fatalf("create directory = %q; want %q", dir, project)
		}
		return "ses_new", nil, errors.New("session ses_new was saved but could not open in tmux")
	}
	_, scan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m.Update(scan())
	press(m, "n")
	if m.dialog == nil || m.dialog.title != "New OpenCode session" || m.dialog.input.Value() != project {
		t.Fatalf("unexpected new session dialog: %+v", m.dialog)
	}
	_, create := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	press(m, "n", "v")
	if m.dialog != nil || m.provider != openCodeView || m.pendingActions != 1 {
		t.Fatal("creation was duplicated or provider changed while it was pending")
	}
	_, refresh := m.Update(create())
	if refresh == nil || m.selID != "ses_new" || m.pendingActions != 0 || !strings.Contains(m.status, "was saved but could not open") {
		t.Fatalf("creation failure: selected=%q, status=%q, pending=%d", m.selID, m.status, m.pendingActions)
	}
}

func TestOpenCodeDelete(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			m := newTestModel(t, 60, 12)
			deleted, calls := false, 0
			m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
				if deleted {
					return manager.Snapshot{}, nil
				}
				s := provider.Session{ID: "ses_target", Title: strings.Repeat("long title ", 10)}
				return manager.Snapshot{Items: []manager.Item{{Session: s}}}, nil
			}
			m.openCodeDelete = func(_ context.Context, id string) error {
				calls++
				if id != "ses_target" {
					t.Fatalf("delete was called for %q", id)
				}
				if fail {
					return errors.New("service refused deletion")
				}
				deleted = true
				return nil
			}
			press(m, "D")
			if m.dialog != nil || m.helpKeys().Delete.Enabled() || calls != 0 {
				t.Fatal("delete is available outside the OpenCode view")
			}
			_, scan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
			m.Update(scan())
			if !m.helpKeys().Delete.Enabled() {
				t.Fatal("delete is missing from OpenCode help")
			}
			press(m, "D")
			out := m.render()
			if m.dialog == nil || !strings.Contains(out, "ses_target") || !strings.Contains(out, "child sessions") || !strings.Contains(out, "cannot be undone") {
				t.Fatalf("delete confirmation missing target or warning:\n%s", out)
			}
			if lines := strings.Split(out, "\n"); len(lines) != m.height {
				t.Fatalf("delete confirmation has %d lines; want %d", len(lines), m.height)
			} else {
				for _, line := range lines {
					if lipgloss.Width(line) > m.width {
						t.Fatalf("delete confirmation exceeds terminal width: %q", line)
					}
				}
			}
			_, cancel := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
			if cancel != nil || m.dialog != nil || m.pendingActions != 0 {
				t.Fatal("cancel did not close the confirmation without starting deletion")
			}
			press(m, "D")
			_, remove := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
			press(m, "D", "v")
			if remove == nil || calls != 0 || m.dialog != nil || m.provider != openCodeView || m.pendingActions != 1 {
				t.Fatal("delete was duplicated or provider changed while it was pending")
			}
			_, result := m.Update(remove())
			if calls != 1 || m.pendingActions != 0 || result == nil {
				t.Fatalf("delete did not finish: %d calls, %d actions pending", calls, m.pendingActions)
			}
			if fail {
				if m.statusLevel != levelError || !strings.Contains(m.status, "service refused deletion") || m.selected() == nil {
					t.Fatalf("delete failure did not preserve the session and show the error: %q", m.status)
				}
			} else {
				if !strings.Contains(m.status, "Deleted OpenCode session") {
					t.Fatalf("delete success not shown: %q", m.status)
				}
				m.Update(result().(tea.BatchMsg)[1]())
				if m.selected() != nil {
					t.Fatal("deleted session remained listed after refresh")
				}
			}
		})
	}
}

func TestOpenCodeActivityCanBeFilteredAndHidden(t *testing.T) {
	m := newTestModel(t, 140, 30)
	hidden, err := idset.Load(filepath.Join(t.TempDir(), "hidden.json"), "hidden")
	if err != nil {
		t.Fatal(err)
	}
	m.preferences[openCodeView].Hidden = hidden
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		return manager.Snapshot{Items: []manager.Item{
			{Session: provider.Session{Host: "local", ID: "ses_active", Title: "Working"}, State: manager.StateExternal},
			{Session: provider.Session{Host: "local", ID: "ses_busy", Title: "Managed"}, State: manager.StateBusy,
				Tmux: &tmux.Session{Name: "oc-ses_busy"}},
			{Session: provider.Session{Host: "local", ID: "ses_unknown", Title: "Unavailable"}, State: manager.StateUnknown},
		}}, nil
	}
	_, scan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m.Update(scan())
	for _, text := range []string{"▲ external", "● busy", "? unknown"} {
		if !strings.Contains(ansi.Strip(m.render()), text) {
			t.Errorf("OpenCode view lacks %q", text)
		}
	}
	m.setQuery("status:external")
	if got := strings.Join(titles(m), ","); got != "Working" {
		t.Fatalf("external filter = %q", got)
	}
	for _, tc := range []struct{ filter, id string }{
		{"status:external", "ses_active"}, {"status:busy", "ses_busy"},
	} {
		m.setQuery(tc.filter)
		press(m, "H")
		if m.dialog == nil || !strings.Contains(m.dialog.body, "OpenCode keeps running") {
			t.Fatal("hide dialog did not explain that activity continues")
		}
		press(m, "y")
		if m.pendingActions != 0 || !hidden.Has("local", tc.id) {
			t.Fatalf("hide did not stay local for %s", tc.id)
		}
	}
}

func TestOpenCodePreviewDiscardsStaleResults(t *testing.T) {
	m := newTestModel(t, 140, 30)
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) {
		return manager.Snapshot{Items: []manager.Item{
			{Session: provider.Session{ID: "b", Title: "First session", LastActive: testNow}},
			{Session: provider.Session{ID: "other", Title: "Second session", LastActive: testNow.Add(-time.Hour)}},
		}}, nil
	}
	canceled := map[string]bool{}
	m.openCodeLoad = func(ctx context.Context, s provider.Session, n int) (provider.Transcript, error) {
		if n != m.cfg.PreviewMessages {
			t.Fatalf("preview count = %d; want %d", n, m.cfg.PreviewMessages)
		}
		canceled[s.ID] = ctx.Err() != nil
		return provider.Transcript{Messages: []provider.Message{{Role: provider.RoleUser, Text: "Preview for " + s.Title}}}, nil
	}
	_, scan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	_, first := m.Update(scan())
	press(m, "G")
	_, second := m.Update(previewDueMsg{seq: m.previewSeq})
	m.Update(first())
	if !canceled["b"] || len(m.transcripts) != 0 || strings.Contains(ansi.Strip(m.vp.View()), "Preview for First session") {
		t.Fatal("preview for the previous selection was not canceled and discarded")
	}
	m.Update(second())
	if canceled["other"] || !strings.Contains(ansi.Strip(m.vp.View()), "Preview for Second session") {
		t.Fatal("preview for the current selection did not render")
	}

	press(m, "g")
	_, firstAgain := m.Update(previewDueMsg{seq: m.previewSeq})
	_, claudeScan := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m.Update(claudeScan())
	m.Update(firstAgain())
	if !canceled["b"] || len(m.transcripts) != 0 || strings.Contains(ansi.Strip(m.vp.View()), "Preview for First session") {
		t.Fatal("OpenCode preview leaked into Claude Code after switching")
	}
}

func TestSwitchWaitsForClaudeAction(t *testing.T) {
	m := newTestModel(t, 100, 24)
	m.openCodeScan = func(context.Context) (manager.Snapshot, error) { return manager.Snapshot{}, nil }
	action := m.pendingAction(func() tea.Msg { return actionMsg{err: errors.New("fixture failure")} })
	press(m, "v")
	if m.provider != claudeView || !strings.Contains(m.status, "Wait for the Claude Code action") {
		t.Fatal("switched with a Claude action in flight")
	}
	m.Update(action())
	press(m, "v")
	if m.provider != openCodeView || m.status != "" {
		t.Fatal("could not switch after the Claude action completed")
	}
}

func TestKeys(t *testing.T) {
	m := newTestModel(t, 140, 30)

	press(m, "s") // sort by cost
	if got := strings.Join(titles(m), ","); got != "Fix login bug,Deploy the API,Write docs" {
		t.Errorf("order by cost = %s", got)
	}
	press(m, "s") // by project
	if got := strings.Join(titles(m), ","); got != "Deploy the API,Fix login bug,Write docs" {
		t.Errorf("order by project = %s", got)
	}

	if !strings.Contains(m.render(), "▾ Today (2)") {
		t.Error("not grouped by last by default")
	}
	press(m, "S", "S") // last → none → project
	if !strings.Contains(m.render(), "▾ /srv/web (2)") {
		t.Error("group header missing")
	}
	press(m, "G")
	if it := m.selected(); it == nil || it.Session.Title != "Write docs" {
		t.Errorf("bottom selected %+v", it)
	}

	press(m, "/", "d", "o", "c", "s", "enter")
	if got := strings.Join(titles(m), ","); got != "Write docs" {
		t.Errorf("filtered = %s", got)
	}
	press(m, "esc")
	if len(titles(m)) != 3 {
		t.Error("esc did not clear the filter")
	}

	// x on a session without tmux reports an error instead of a dialog.
	press(m, "x")
	if m.dialog != nil || m.statusLevel != levelError {
		t.Errorf("kill without tmux: dialog=%v status=%q", m.dialog, m.status)
	}
}

func TestExternalResumeAsks(t *testing.T) {
	m := newTestModel(t, 140, 30)
	p := provider.Process{PID: 42, SessionID: "b"}
	m.onResumeReady(resumeReadyMsg{err: &manager.ExternalError{Process: p}, session: provider.Session{ID: "b", Title: "Fix login bug"}})
	if m.dialog == nil || !strings.Contains(m.dialog.body, "pid 42") {
		t.Fatalf("dialog = %+v", m.dialog)
	}
	press(m, "n")
	if m.dialog != nil {
		t.Error("n did not close the dialog")
	}
}

func TestPinKey(t *testing.T) {
	m := newTestModel(t, 140, 30)
	store, err := idset.Load(filepath.Join(t.TempDir(), "pins.json"), "pins")
	if err != nil {
		t.Fatal(err)
	}
	m.preferences[claudeView].Pins = store

	press(m, "G") // select the oldest session, "Write docs"
	press(m, "P")
	if !store.Has("local", "c") {
		t.Fatal("P did not pin the selected session")
	}
	out := m.render()
	if !strings.Contains(out, "▾ Pinned (1)") || !strings.Contains(out, strings.Repeat("─", 20)) {
		t.Error("pinned group or divider missing")
	}
	if got := strings.Join(titles(m), ","); got != "Write docs,Fix login bug,Deploy the API" {
		t.Errorf("order = %s", got)
	}
	if it := m.selected(); it == nil || it.Session.ID != "c" {
		t.Error("selection did not follow the pinned session")
	}

	press(m, "P")
	if store.Has("local", "c") || strings.Contains(m.render(), "Pinned") {
		t.Error("P did not unpin")
	}
}

func TestRenameKey(t *testing.T) {
	m := newTestModel(t, 140, 30)
	store, err := names.Load(filepath.Join(t.TempDir(), "names.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.preferences[claudeView].Names = store

	press(m, "G") // "Write docs"
	press(m, "R")
	if m.dialog == nil || m.dialog.input == nil || m.dialog.input.Value() != "Write docs" {
		t.Fatalf("rename dialog = %+v", m.dialog)
	}
	press(m, "enter") // unchanged: nothing is stored
	if got := store.Get("local", "c"); got != "" {
		t.Errorf("unchanged rename stored %q", got)
	}

	press(m, "R")
	m.dialog.input.SetValue("  handbook  ")
	press(m, "enter")
	if got := store.Get("local", "c"); got != "handbook" {
		t.Fatalf("stored name = %q", got)
	}
	if out := ansi.Strip(m.render()); !strings.Contains(out, "handbook · Write docs") {
		t.Error("preview header lacks name · title")
	}
	for _, q := range []string{"handbook", "write docs"} {
		m.setQuery(q)
		if it := m.selected(); it == nil || it.Session.ID != "c" || len(m.rows) == 0 {
			t.Errorf("filter %q did not match the renamed session", q)
		}
	}
	m.setQuery("")

	// The list shows the name in place of the title.
	row := ""
	for _, l := range strings.Split(m.render(), "\n") {
		if strings.Contains(l, "/srv/web") && strings.Contains(l, "handbook") {
			row = l
		}
	}
	if row == "" || strings.Contains(row, "Write docs") {
		t.Errorf("list row = %q", row)
	}

	press(m, "R")
	m.dialog.input.SetValue("")
	press(m, "enter")
	if got := store.Get("local", "c"); got != "" || strings.Contains(m.render(), "handbook") {
		t.Errorf("empty input did not remove the name (%q)", got)
	}
}

func TestHideKey(t *testing.T) {
	m := newTestModel(t, 140, 30)
	set, err := idset.Load(filepath.Join(t.TempDir(), "hidden.json"), "hidden")
	if err != nil {
		t.Fatal(err)
	}
	m.preferences[claudeView].Hidden = set

	// A running session: the dialog says what gets stopped; n leaves it alone.
	press(m, "g") // "Fix login bug", external pid 42
	press(m, "H")
	if m.dialog == nil || !strings.Contains(m.dialog.body, "SIGTERM") || !strings.Contains(m.dialog.body, "pid 42") {
		t.Fatalf("dialog = %+v", m.dialog)
	}
	press(m, "n")
	if set.Has("local", "b") {
		t.Error("n hid the session")
	}

	press(m, "G") // "Write docs", saved
	press(m, "H")
	if m.dialog == nil || m.dialog.title != "Hide session?" {
		t.Fatalf("dialog = %+v", m.dialog)
	}
	press(m, "y")
	if !set.Has("local", "c") {
		t.Fatal("y did not hide the session")
	}
	if got := strings.Join(titles(m), ","); got != "Fix login bug,Deploy the API" {
		t.Errorf("titles = %s", got)
	}
	if out := ansi.Strip(m.render()); !strings.Contains(out, "2/3 shown · 1 hidden") {
		t.Error("top bar lacks the hidden count")
	}

	press(m, "U")
	if got := len(titles(m)); got != 3 {
		t.Errorf("U shows %d sessions, want 3", got)
	}
	press(m, "G", "H")
	if m.dialog == nil || m.dialog.title != "Unhide session?" {
		t.Fatalf("dialog = %+v", m.dialog)
	}
	press(m, "y")
	if set.Has("local", "c") || strings.Contains(ansi.Strip(m.render()), "1 hidden") {
		t.Error("y did not unhide the session")
	}
}

func TestExportImportDialogs(t *testing.T) {
	m := newTestModel(t, 140, 30)
	m.cfg.BackupDir = "/backups"

	press(m, "G", "E") // "Write docs"
	if m.dialog == nil || m.dialog.title != "Export session" || m.dialog.input.Value() != "/backups/c.tar.gz" {
		t.Fatalf("export dialog = %+v", m.dialog)
	}
	press(m, "esc")

	press(m, "I")
	if m.dialog == nil || m.dialog.title != "Import session" || m.dialog.input.Value() != "/backups/" {
		t.Fatalf("import dialog = %+v", m.dialog)
	}
	press(m, "esc")

	info := provider.BackupInfo{
		Backup:       provider.Backup{SessionID: "c", CWD: "/srv/web", Title: "Write docs", Version: "2.1.300"},
		Exists:       true,
		LocalVersion: "2.1.99",
	}
	m.onInspect(inspectMsg{path: "/backups/c.tar.gz", info: info})
	if m.dialog == nil || m.dialog.input.Value() != "/srv/web" {
		t.Fatalf("project dialog = %+v", m.dialog)
	}
	body := ansi.Strip(m.dialog.body)
	for _, want := range []string{"already exists here", "v2.1.99, older than v2.1.300"} {
		if !strings.Contains(body, want) {
			t.Errorf("dialog lacks %q:\n%s", want, body)
		}
	}
}

func TestOlderVersion(t *testing.T) {
	for _, c := range []struct {
		local, v string
		want     bool
	}{
		{"2.1.99", "2.1.300", true},
		{"2.1.300", "2.1.300", false},
		{"2.2.0", "2.1.300", false},
		{"", "2.1.300", false},
		{"2.1.300", "", false},
		{"2.1.x", "2.1.300", false},
	} {
		if got := olderVersion(c.local, c.v); got != c.want {
			t.Errorf("olderVersion(%q, %q) = %v", c.local, c.v, got)
		}
	}
}
