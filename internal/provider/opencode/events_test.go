package opencode

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type eventExecutor struct{}

func (eventExecutor) Name() string  { return "local" }
func (eventExecutor) IsLocal() bool { return true }
func (eventExecutor) Run(context.Context, io.Reader, string, ...string) ([]byte, error) {
	panic("unexpected Run")
}
func (eventExecutor) Interactive(string, ...string) *exec.Cmd {
	return exec.Command("printf", "data: {\"type\":\"server.connected\"}\n\n")
}

func TestWatchEventsReconnectsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	changes := NewClient("").watchEvents(ctx, eventExecutor{}, 10*time.Millisecond)
	for range 2 {
		select {
		case <-changes:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("no event from stream or reconnect")
		}
	}
	cancel()
	select {
	case _, ok := <-changes:
		if ok {
			// A notification can already be buffered at cancellation.
			select {
			case _, ok = <-changes:
				if ok {
					t.Fatal("channel remained open")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("watcher did not stop")
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop")
	}
}

func TestReadEventsFiltersAndCoalesces(t *testing.T) {
	changes := make(chan struct{}, 1)
	readEvents(strings.NewReader(": heartbeat\n\ndata: {\"type\":\"session.text.delta\"}\n\ndata: {\"type\":\"session.renamed\",\"data\":{\"title\":\"new\"}}\n\ndata: {\"type\":\"session.created\"}\n\n"), changes)
	if len(changes) != 1 {
		t.Fatalf("got %d notifications, want one coalesced notification", len(changes))
	}
}

func TestReadEventsSkipsOversizedLines(t *testing.T) {
	changes := make(chan struct{}, 1)
	stream := "data: " + strings.Repeat("x", 2*1024*1024) + "\n\ndata: {\"type\":\"session.renamed\"}\n\n"
	readEvents(strings.NewReader(stream), changes)
	if len(changes) != 1 {
		t.Fatal("event after oversized line was not delivered")
	}
}

func TestSessionListEvent(t *testing.T) {
	for _, name := range []string{"server.connected", "session.created", "session.renamed", "session.deleted", "session.execution.started", "form.replied"} {
		if !sessionListEvent(name) {
			t.Errorf("%s should refresh", name)
		}
	}
	for _, name := range []string{"session.text.delta", "session.tool.success", "session.viewed", ""} {
		if sessionListEvent(name) {
			t.Errorf("%s should not refresh", name)
		}
	}
}
