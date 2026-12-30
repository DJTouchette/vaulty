package mcp

import (
	"context"
	"encoding/json"
	"time"
)

// disconnectGrace lets a command finish when the client closes the connection
// right after asking, as a script piping requests in does.
const disconnectGrace = 5 * time.Second

// during runs fn while still listening to the client, so that cancelling the
// request, or going away, stops the command. Other requests wait their turn.
func (s *Server) during(fn func(context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(ctx)
	}()

	lines := s.lines
	for {
		select {
		case <-done:
			return
		case line, ok := <-lines:
			if !ok {
				lines = nil
				timer := time.AfterFunc(disconnectGrace, cancel)
				defer timer.Stop()
				continue
			}
			var msg struct {
				Method string `json:"method"`
				Params struct {
					RequestID any `json:"requestId"`
				} `json:"params"`
			}
			switch {
			case json.Unmarshal(line, &msg) == nil && msg.Method == "ping":
				s.handleLine(line)
			case msg.Method == "notifications/cancelled" && msg.Params.RequestID == s.current:
				cancel()
			default:
				s.pending = append(s.pending, line)
			}
		}
	}
}
