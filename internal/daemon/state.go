package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djtouchette/vaulty/internal/fsutil"
)

// State records where a running daemon listens. It is stored in the PID file,
// so stop and reload reach the daemon whatever config the caller is using.
type State struct {
	PID    int    `json:"pid"`
	Socket string `json:"socket,omitempty"`
	Port   int    `json:"port,omitempty"`
}

// ReadState reads the PID file. Daemons before v0.4 wrote only a number.
func ReadState() (State, error) {
	var st State
	data, err := os.ReadFile(pidFilePath())
	if err != nil {
		return st, err
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
		return State{PID: pid}, nil
	}
	return st, json.Unmarshal(data, &st)
}

func (st State) client() *Client {
	c := NewClient(st.Socket, st.Port)
	c.httpClient.Timeout = 2 * time.Second
	return c
}

// Alive reports whether the recorded process is a Vaulty daemon that is still
// running. A PID alone proves nothing: after a crash or a reboot it can belong
// to any other process.
func (st State) Alive() bool {
	if st.PID <= 0 || !IsProcessAlive(st.PID) {
		return false
	}
	if st.Socket == "" && st.Port == 0 {
		return true // written by an older version, which could not be asked
	}
	resp, err := st.client().Send(Request{Action: "ping"})
	return err == nil && resp.PID == st.PID
}

// Running returns the state of the running daemon, if there is one.
func Running() (State, bool) {
	st, err := ReadState()
	if err != nil {
		return st, false
	}
	return st, st.Alive()
}

func configDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "vaulty")
}

// LogPath is where a background daemon writes its own messages.
func LogPath() string { return filepath.Join(configDir(), "daemon.log") }

// The HTTP listener can be reached by every user and every web page on this
// machine, unlike the socket. Callers prove they can read the owner's files by
// sending this token.
func tokenPath() string { return filepath.Join(configDir(), "daemon.token") }

func newToken(path string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating token: %w", err)
	}
	token := hex.EncodeToString(raw)
	if err := fsutil.WriteSecretFile(path, []byte(token)); err != nil {
		return "", fmt.Errorf("writing token: %w", err)
	}
	return token, nil
}

func readToken() string {
	data, _ := os.ReadFile(tokenPath())
	return strings.TrimSpace(string(data))
}
