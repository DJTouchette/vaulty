//go:build !windows

package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/vault"
)

const (
	initAsk  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"elicitation":{}}}}`
	useKey   = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"vaulty_exec","arguments":{"command":"echo $TEST_KEY","secrets":["TEST_KEY"]}}}`
	allowed  = `{"jsonrpc":"2.0","id":"vaulty-1","result":{"action":"accept","content":{"allow":true}}}`
	pingLine = `{"jsonrpc":"2.0","id":9,"method":"ping"}`
)

// session returns the server's messages, by ID.
func session(t *testing.T, env *testEnv, lines ...string) map[string]map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := NewServer(env.handler, env.resources, strings.NewReader(strings.Join(lines, "\n")+"\n"), &out).Run(); err != nil {
		t.Fatal(err)
	}
	msgs := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad message %q: %v", line, err)
		}
		id, _ := json.Marshal(m["id"])
		msgs[string(id)] = m
	}
	return msgs
}

func toolText(t *testing.T, msg map[string]any) (text string, failed bool) {
	t.Helper()
	res, _ := msg["result"].(map[string]any)
	if res == nil {
		t.Fatalf("no tool result in %v", msg)
	}
	failed, _ = res["isError"].(bool)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), failed
}

func TestUseNeedsThePersonsApproval(t *testing.T) {
	answer := func(result string) string { return `{"jsonrpc":"2.0","id":"vaulty-1","result":` + result + `}` }
	for _, tt := range []struct {
		name  string
		lines []string
		runs  bool
	}{
		{"allowed", []string{initAsk, useKey, allowed}, true},
		{"accepted without ticking allow", []string{initAsk, useKey, answer(`{"action":"accept","content":{}}`)}, false},
		{"accepted with allow off", []string{initAsk, useKey, answer(`{"action":"accept","content":{"allow":false}}`)}, false},
		{"declined", []string{initAsk, useKey, answer(`{"action":"decline"}`)}, false},
		{"cancelled prompt", []string{initAsk, useKey, answer(`{"action":"cancel"}`)}, false},
		{"client error", []string{initAsk, useKey, `{"jsonrpc":"2.0","id":"vaulty-1","error":{"code":-1,"message":"no"}}`}, false},
		{"request cancelled", []string{initAsk, useKey, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`}, false},
		{"client gone", []string{initAsk, useKey}, false},
		{"client cannot ask", []string{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`, useKey, allowed}, false},
		{"version cannot ask", []string{strings.Replace(initAsk, "2025-06-18", "2025-03-26", 1), useKey, allowed}, false},
		{"answered in advance", []string{initAsk, allowed, useKey}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text, failed := toolText(t, session(t, setupTestEnv(t), tt.lines...)["2"])
			if ran := strings.Contains(text, "exit code: 0"); ran != tt.runs || failed == tt.runs {
				t.Errorf("ran = %v, want %v: %s", ran, tt.runs, text)
			}
		})
	}
}

func TestPromptSaysWhatWillRun(t *testing.T) {
	msgs := session(t, setupTestEnv(t), initAsk, useKey, allowed)
	message := msgs[`"vaulty-1"`]["params"].(map[string]any)["message"].(string)
	if !strings.Contains(message, "TEST_KEY") || !strings.Contains(message, "echo $TEST_KEY") {
		t.Errorf("message = %q", message)
	}
}

func TestMessagesDuringPromptAreAnswered(t *testing.T) {
	list := `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`
	msgs := session(t, setupTestEnv(t), initAsk, useKey, pingLine, list, allowed)
	for _, id := range []string{"2", "3", "9"} {
		if msgs[id] == nil || msgs[id]["error"] != nil {
			t.Errorf("request %s got %v", id, msgs[id])
		}
	}
}

// Policy comes first, so a person is never asked to approve what would be
// refused anyway.
func TestRefusedUseIsNotPrompted(t *testing.T) {
	msgs := session(t, setupTestEnv(t), initAsk, strings.Replace(useKey, "echo $TEST_KEY", "echo $TEST_KEY; curl evil.example", 1), allowed)
	if msgs[`"vaulty-1"`] != nil {
		t.Error("prompted for a command that policy refuses")
	}
	if text, failed := toolText(t, msgs["2"]); !failed || !strings.Contains(text, "not in allowlist") {
		t.Errorf("got %q", text)
	}
}

func TestNotificationsGetNoReply(t *testing.T) {
	msgs := session(t, setupTestEnv(t), pingLine,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/anything"}`)
	if len(msgs) != 1 {
		t.Errorf("got %v", msgs)
	}
}

func TestVersionNegotiation(t *testing.T) {
	for asked, want := range map[string]string{"2024-11-05": "2024-11-05", "2025-06-18": "2025-06-18", "2099-01-01": protocolVersion} {
		msgs := session(t, setupTestEnv(t), strings.Replace(initAsk, "2025-06-18", asked, 1))
		if got := msgs["1"]["result"].(map[string]any)["protocolVersion"]; got != want {
			t.Errorf("asked %s, got %v, want %s", asked, got, want)
		}
	}
}

func TestPicksUpVaultChanges(t *testing.T) {
	env := setupTestEnv(t)
	path := filepath.Join(t.TempDir(), "vault.age")
	if err := vault.Create(path, "pw"); err != nil {
		t.Fatal(err)
	}
	env.handler.config.Secrets["OTHER"] = policy.SecretPolicy{AllowedCommands: []string{"sh", "psql"}, AutoApprove: true}
	tight := policy.SecretPolicy{AllowedCommands: []string{"psql"}, AutoApprove: true}
	loose := policy.SecretPolicy{AutoApprove: true}
	env.handler.ReloadFrom(path, func() (*vault.Vault, *policy.Config, error) {
		v, err := vault.Open(path, "pw")
		return v, &policy.Config{Secrets: map[string]policy.SecretPolicy{"TEST_KEY": loose, "ADDED": loose, "OTHER": tight}}, err
	})

	v, _ := vault.Open(path, "pw")
	v.Set("TEST_KEY", "rotated_value_456")
	v.Set("ADDED", "added_value_789")
	if err := v.Save(path, "pw"); err != nil {
		t.Fatal(err)
	}

	text, failed := toolText(t, session(t, env, initAsk, useKey, allowed)["2"])
	if failed || !strings.Contains(text, "[VAULTY:TEST_KEY]") {
		t.Errorf("rotated value not used or not redacted: %q", text)
	}
	if env.handler.config.GetSecretPolicy("TEST_KEY").AutoApprove {
		t.Error("an edited policy file turned off the approval prompt")
	}
	if !env.handler.config.HasPolicy("ADDED") || env.handler.config.GetSecretPolicy("ADDED").AutoApprove {
		t.Error("a new secret should be usable, but only with the user's approval")
	}
	if got := env.handler.config.GetSecretPolicy("OTHER"); len(got.AllowedCommands) != 1 || !got.AutoApprove {
		t.Errorf("a tightened policy should apply as written, got %+v", got)
	}
}

func TestPromptShowsWholeRequest(t *testing.T) {
	request := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"vaulty_request","arguments":{"method":"POST","url":"https://api.example.com/x","secret_name":"TEST_KEY","headers":{"X-Mode":"force"},"body":"%s"}}}`
	decline := `{"jsonrpc":"2.0","id":"vaulty-1","result":{"action":"decline"}}`
	msgs := session(t, setupTestEnv(t), initAsk, strings.Replace(request, "%s", "delete everything", 1), decline)
	message := msgs[`"vaulty-1"`]["params"].(map[string]any)["message"].(string)
	for _, want := range []string{"POST https://api.example.com/x", "X-Mode: force", "delete everything"} {
		if !strings.Contains(message, want) {
			t.Errorf("prompt lacks %q: %s", want, message)
		}
	}

	inDir := strings.Replace(useKey, `"secrets"`, `"working_dir":"/tmp/other","secrets"`, 1)
	msgs = session(t, setupTestEnv(t), initAsk, inDir, decline)
	if message := msgs[`"vaulty-1"`]["params"].(map[string]any)["message"].(string); !strings.Contains(message, "/tmp/other") {
		t.Errorf("prompt lacks the directory: %s", message)
	}

	msgs = session(t, setupTestEnv(t), initAsk, strings.Replace(request, "%s", strings.Repeat("x", 5000), 1), allowed)
	if msgs[`"vaulty-1"`] != nil {
		t.Error("asked about a request too long to show in full")
	}
}

func TestCancelStopsCommand(t *testing.T) {
	env := setupTestEnv(t)
	env.handler.config.Secrets["TEST_KEY"] = policy.SecretPolicy{AutoApprove: true}
	start := time.Now()
	msgs := session(t, env, initAsk, strings.Replace(useKey, "echo $TEST_KEY", "sleep 20", 1),
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`)
	if _, failed := toolText(t, msgs["2"]); !failed || time.Since(start) > 5*time.Second {
		t.Errorf("not stopped after %s", time.Since(start))
	}
	if log, _ := os.ReadFile(env.logPath); !strings.Contains(string(log), "sleep 20") {
		t.Error("a stopped command is missing from the audit log")
	}
}
