package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// confirmTimeout is how long a person has to answer before the use is refused.
const confirmTimeout = 5 * time.Minute

var errCannotAsk = errors.New("this use needs the user's approval, but the MCP client cannot show them a prompt (it does not support elicitation). " +
	"Tell the user: they can use a client that does, or set auto_approve = true for this secret in vaulty.toml and restart the server")

const confirmField = "allow"

// ask puts a yes/no question to the person through elicitation/create and waits
// for the answer. Requests that arrive meanwhile are kept for later, except
// ping, which clients use to check that the server is alive.
func (s *Server) ask(message string) (bool, error) {
	if !s.canAsk {
		return false, errCannotAsk
	}
	s.askID++
	id := fmt.Sprintf("vaulty-%d", s.askID)
	s.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "elicitation/create",
		"params": map[string]any{
			"message": message,
			// The form needs a field: some clients accept an empty one without
			// showing it. There is no default, so yes is never pre-selected.
			"requestedSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					confirmField: map[string]any{
						"type":        "boolean",
						"title":       "Allow",
						"description": "Allow this use of the secret?",
					},
				},
				"required": []string{confirmField},
			},
		},
	})

	timeout := time.NewTimer(confirmTimeout)
	defer timeout.Stop()
	for {
		select {
		case <-timeout.C:
			return false, errors.New("the user did not answer the approval prompt in time")
		case line, ok := <-s.lines:
			if !ok {
				return false, errors.New("the client disconnected before the user answered")
			}
			var msg struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
				Params struct {
					RequestID any `json:"requestId"`
				} `json:"params"`
				Result struct {
					Action  string         `json:"action"`
					Content map[string]any `json:"content"`
				} `json:"result"`
				Error *RPCError `json:"error"`
			}
			if json.Unmarshal(line, &msg) != nil {
				s.pending = append(s.pending, line)
				continue
			}
			switch {
			case msg.Method == "ping":
				s.handleLine(line)
			case msg.Method == "notifications/cancelled" && msg.Params.RequestID == s.current:
				return false, errors.New("the request was cancelled")
			case msg.Method != "" || msg.ID != id:
				s.pending = append(s.pending, line)
			case msg.Error != nil:
				return false, fmt.Errorf("the client could not show the approval prompt: %s", msg.Error.Message)
			default:
				allow, _ := msg.Result.Content[confirmField].(bool)
				return msg.Result.Action == "accept" && allow, nil
			}
		}
	}
}
