package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/ehsanaghajouei/agents-session-manager/internal/host"
)

// WatchEvents sends coalesced notifications until ctx is cancelled. Polling
// remains the fallback if the experimental event stream is unavailable.
func (c *Client) WatchEvents(ctx context.Context, ex host.Executor) <-chan struct{} {
	return c.watchEvents(ctx, ex, 5*time.Second)
}

func (c *Client) watchEvents(ctx context.Context, ex host.Executor, retry time.Duration) <-chan struct{} {
	changes := make(chan struct{}, 1)
	if !ex.IsLocal() {
		close(changes)
		return changes
	}
	go func() {
		defer close(changes)
		for ctx.Err() == nil {
			c.streamEvents(ctx, ex, changes)
			timer := time.NewTimer(retry)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return changes
}

func (c *Client) streamEvents(ctx context.Context, ex host.Executor, changes chan<- struct{}) {
	cmd := ex.Interactive(c.bin, "api", "get", "/api/event")
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
		case <-done:
		}
	}()
	readEvents(stdout, changes)
	close(done)
	_ = cmd.Wait()
}

// readEvents ignores event payloads other than their type, and bounds memory
// used for large message or tool events.
func readEvents(r io.Reader, changes chan<- struct{}) {
	const maxEvent = 1024 * 1024
	reader := bufio.NewReader(r)
	var data strings.Builder
	oversized := false
	for {
		line, err := reader.ReadSlice('\n')
		if !oversized && data.Len()+len(line) > maxEvent {
			oversized = true
			data.Reset()
		}
		// ReadSlice may return a fragment of a long line.
		for err == bufio.ErrBufferFull {
			if !oversized {
				data.Write(line)
			}
			line, err = reader.ReadSlice('\n')
			if !oversized && data.Len()+len(line) > maxEvent {
				oversized = true
				data.Reset()
			}
		}
		if oversized {
			if len(line) > 0 && line[len(line)-1] == '\n' {
				oversized = false
			}
		} else {
			data.Write(line)
			text := strings.TrimSpace(data.String())
			data.Reset()
			if strings.HasPrefix(text, "data:") {
				var event struct {
					Type string `json:"type"`
				}
				if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(text, "data:"))), &event) == nil && sessionListEvent(event.Type) {
					select {
					case changes <- struct{}{}:
					default:
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func sessionListEvent(t string) bool {
	switch t {
	case "server.connected", "session.created", "session.renamed", "session.metadata.updated",
		"session.deleted", "session.forked", "session.moved", "session.archived", "session.unarchived",
		"session.agent.selected", "session.model.selected", "session.execution.started",
		"session.execution.succeeded", "session.execution.failed", "session.execution.interrupted",
		"session.idle", "session.usage.updated", "form.created", "form.replied", "form.cancelled":
		return true
	}
	return false
}
