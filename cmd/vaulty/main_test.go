//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/spf13/cobra"

	"github.com/djtouchette/vaulty/pkg/embedded"
)

// The test binary doubles as the vaulty program, so these tests run the real
// commands, including a daemon in the background.
func TestMain(m *testing.M) {
	switch os.Getenv("VAULTY_TEST_RUN") {
	case "vaulty":
		main()
	case "embedded":
		host := &cobra.Command{Use: "host"}
		host.AddCommand(embedded.NewCommand("test"))
		if host.Execute() != nil {
			os.Exit(1)
		}
	default:
		os.Exit(m.Run())
	}
}

const passphrase = "correct horse"

type sandbox struct {
	t      *testing.T
	home   string
	dir    string
	config string
	port   int
	run    string // vaulty or embedded
	env    []string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	home, err := os.MkdirTemp("", "v") // t.TempDir is too long for a socket path on macOS
	if err != nil {
		t.Fatal(err)
	}
	home, _ = filepath.EvalSymlinks(home)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	s := &sandbox{t: t, home: home, dir: filepath.Join(home, "project"), config: filepath.Join(home, "vaulty.toml"), port: port, run: "vaulty"}
	s.env = []string{"VAULTY_PASSPHRASE=" + passphrase}
	if err := os.Mkdir(s.dir, 0700); err != nil {
		t.Fatal(err)
	}
	s.writeConfig("")
	t.Cleanup(func() {
		s.try("", "stop")
		os.RemoveAll(home)
	})
	return s
}

func (s *sandbox) writeConfig(extra string) {
	s.t.Helper()
	cfg := fmt.Sprintf("[vault]\npath = %q\nsocket = %q\nhttp_port = %d\n%s", s.vault(), filepath.Join(s.home, "s"), s.port, extra)
	if err := os.WriteFile(filepath.Join(s.dir, "vaulty.toml"), []byte(cfg), 0600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sandbox) vault() string { return filepath.Join(s.home, "vault.age") }

// try runs vaulty in the project directory and returns stdout, stderr and
// whether it succeeded.
func (s *sandbox) try(stdin string, args ...string) (string, string, bool) {
	s.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	if s.run == "embedded" {
		args = append([]string{"vaulty"}, args...)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = s.dir
	cmd.Env = append([]string{"HOME=" + s.home, "PATH=" + os.Getenv("PATH"), "VAULTY_TEST_RUN=" + s.run}, s.env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err == nil
}

func (s *sandbox) ok(args ...string) string { s.t.Helper(); return s.okIn("", args...) }

func (s *sandbox) okIn(stdin string, args ...string) string {
	s.t.Helper()
	out, errOut, ok := s.try(stdin, args...)
	if !ok {
		s.t.Fatalf("vaulty %v failed:\n%s%s", args, out, errOut)
	}
	return out
}

func (s *sandbox) fails(want string, args ...string) {
	s.t.Helper()
	out, errOut, ok := s.try("", args...)
	if ok {
		s.t.Fatalf("vaulty %v should have failed, printed:\n%s", args, out)
	}
	if !strings.Contains(errOut, want) {
		s.t.Errorf("vaulty %v: error %q does not mention %q", args, errOut, want)
	}
}

func TestDaemonLifecycle(t *testing.T) {
	for _, run := range []string{"vaulty", "embedded"} {
		t.Run(run, func(t *testing.T) {
			s := newSandbox(t)
			s.run = run
			s.ok("init")
			s.fails("not running", "stop")
			s.ok("start")
			s.fails("already running", "start")

			// Added while the daemon runs, and usable at once.
			s.ok("set", "TOKEN", "--value", "tok-abcdefgh", "--commands", "printenv")
			if out := s.ok("exec", "--secret", "TOKEN", "--", "printenv", "TOKEN"); out != "[VAULTY:TOKEN]\n" {
				t.Errorf("exec printed %q", out)
			}
			s.ok("stop")
			s.fails("not running", "exec", "--secret", "TOKEN", "--", "printenv", "TOKEN")
			if _, err := os.Stat(filepath.Join(s.home, ".config", "vaulty", "vaulty.pid")); err == nil {
				t.Error("the PID file was left behind")
			}
			s.ok("start")
		})
	}
}

func TestExec(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "FREE", "--value", "free-value-123")
	s.ok("set", "HTTP_ONLY", "--value", "http-value-123", "--domains", "api.example.com")
	s.ok("start")

	if out := s.ok("exec", "--secret", "FREE", "--", "pwd"); strings.TrimSpace(out) != s.dir {
		t.Errorf("ran in %q, want the caller's directory %q", out, s.dir)
	}
	if out := s.ok("exec", "--secret", "FREE", "--", "sh", "-c", "echo 'a  b' $FREE"); out != "a  b [VAULTY:FREE]\n" {
		t.Errorf("arguments were not kept whole: %q", out)
	}
	if out := s.ok("exec", "--secret", "FREE", "--", "echo $FREE | cat"); out != "[VAULTY:FREE]\n" {
		t.Errorf("a single argument should be a shell line, got %q", out)
	}
	if out := s.ok("exec", "--secret", "FREE", "--", "env"); strings.Contains(out, passphrase) {
		t.Error("the command can read the vault passphrase")
	}
	s.fails("limited to HTTP requests", "exec", "--secret", "HTTP_ONLY", "--", "env")
}

func TestStartReportsFailure(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	taken, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.port))
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	s.fails("http_port", "start")
}

func TestHandEditsNeedReload(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "K", "--value", "value-12345", "--commands", "psql")
	s.ok("start")
	s.writeConfig("[secrets.K]\n")
	s.fails("not in allowlist", "exec", "--secret", "K", "--", "printenv", "K")
	s.env = nil
	s.fails("passphrase", "reload")
	s.env = []string{"VAULTY_PASSPHRASE=" + passphrase}
	s.ok("reload")
	s.ok("exec", "--secret", "K", "--", "printenv", "K")
}

func TestConcurrentChangesAllSurvive(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			if _, errOut, ok := s.try("", "set", fmt.Sprintf("P%d", i), "--value", "value", "--commands", "psql"); !ok {
				t.Error(errOut)
			}
		})
	}
	wg.Wait()
	out := s.ok("list")
	for i := range 6 {
		if !strings.Contains(out, fmt.Sprintf("P%d", i)) {
			t.Errorf("P%d was lost:\n%s", i, out)
		}
	}
}

func TestNamedVault(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("init", "-V", "work")
	s.ok("set", "W", "-V", "work", "--value", "work-value", "--commands", "printenv")
	s.ok("start", "-V", "work")
	s.ok("exec", "--secret", "W", "--", "printenv", "W")
	s.ok("exec", "-V", "work", "--secret", "W", "--", "printenv", "W")
	s.ok("stop")
	s.ok("start", "--vaults", "work")
	s.ok("exec", "--secret", "W", "--", "printenv", "W")
}

func TestLongCommandOutlivesIdleTimeout(t *testing.T) {
	s := newSandbox(t)
	s.writeConfig("idle_timeout = \"1s\"\n")
	s.ok("init")
	s.ok("set", "K", "--value", "value-123")
	s.ok("start")
	s.ok("exec", "--secret", "K", "--", "sleep", "2")
	time.Sleep(1500 * time.Millisecond)
	s.fails("not running", "stop")
}

func TestStoppedCommandIsAudited(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "K", "--value", "value-123")
	s.ok("start")
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "exec", "--secret", "K", "--", "touch started; sleep 30")
	cmd.Dir, cmd.Env = s.dir, []string{"HOME=" + s.home, "PATH=" + os.Getenv("PATH"), "VAULTY_TEST_RUN=vaulty"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(s.dir, "started")); return err == nil })
	cmd.Process.Kill()
	cmd.Wait()
	waitFor(t, func() bool {
		log, _ := os.ReadFile(filepath.Join(s.home, ".config", "vaulty", "audit.log"))
		return strings.Contains(string(log), "sleep 30")
	})
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for range 100 {
		if done() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestInitForceLeavesTeamKeysBehind(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(s.home, "key.txt")
	if err := os.WriteFile(key, []byte(id.String()), 0600); err != nil {
		t.Fatal(err)
	}
	s.ok("team", "add", id.Recipient().String(), "--identity", key)
	s.ok("init", "--force")
	s.ok("set", "K", "--value", "v")
	s.ok("list")
}

func TestSetKeepsUnmentionedLimits(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "K", "--value", "one-value", "--domains", "a.example", "--commands", "psql")
	s.ok("set", "K", "--value", "two-value")
	s.ok("allow", "K", "--domains", "b.example")
	data, _ := os.ReadFile(filepath.Join(s.dir, "vaulty.toml"))
	if cfg := string(data); !strings.Contains(cfg, "psql") || !strings.Contains(cfg, "b.example") || strings.Contains(cfg, "a.example") {
		t.Errorf("config:\n%s", cfg)
	}
	s.fails("not found", "allow", "MISSING", "--domains", "b.example")
}

func TestPipedValues(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	const pem = "-----BEGIN KEY-----\nline-one\nline-two\n-----END KEY-----"
	s.okIn(pem+"\n", "set", "PEM")
	if out := s.ok("export-k8s", "--name", "app", "--reveal"); !strings.Contains(out, "LS0tLS1CRUdJTiBLRVktLS0tLQpsaW5lLW9uZQpsaW5lLXR3bwotLS0tLUVORCBLRVktLS0tLQ==") {
		t.Errorf("the value was cut short:\n%s", out)
	}
	s.okIn("rotated-value\n", "rotate", "PEM")
	if out := s.ok("export-k8s", "--name", "app", "--reveal"); !strings.Contains(out, "cm90YXRlZC12YWx1ZQ==") {
		t.Errorf("not rotated:\n%s", out)
	}
}

func TestExportsAreGuarded(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "K", "--value", "export-value")
	s.fails("--reveal", "export-k8s", "--name", "app")
	s.fails("--reveal", "export-docker")
	s.fails("--reveal", "export-rails")
	out := filepath.Join(s.home, "secret.yaml")
	if err := os.WriteFile(out, nil, 0644); err != nil {
		t.Fatal(err)
	}
	s.ok("export-k8s", "--name", "app", "--out", out)
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("mode = %v, want 0600", info.Mode())
	}
}

func TestInitForceKeepsOldVault(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	before, _ := os.ReadFile(s.vault())
	s.ok("init", "--force")
	backups, _ := filepath.Glob(s.vault() + ".bak-*")
	if len(backups) != 1 {
		t.Fatalf("backups: %v", backups)
	}
	if after, _ := os.ReadFile(backups[0]); !bytes.Equal(before, after) {
		t.Error("the backup differs from the old vault")
	}
}

func TestTeam(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "K", "--value", "team-value")
	keys := map[string]string{}
	key := func(who string) string {
		id, err := age.GenerateX25519Identity()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(s.home, who+".txt")
		if err := os.WriteFile(path, []byte(id.String()+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		keys[who] = id.Recipient().String()
		return path
	}
	me, colleague := key("me"), key("colleague")

	// Each of these would leave nobody here able to open the vault.
	s.fails("--identity", "team", "add", keys["colleague"])
	s.fails("lock you out", "team", "add", keys["colleague"], "--identity", me)
	s.ok("list")

	s.ok("team", "add", keys["me"], "--identity", me)
	s.env = nil
	s.ok("list", "--identity", me)
	s.fails("", "list", "--identity", colleague)

	s.ok("team", "add", keys["colleague"], "--identity", me)
	s.ok("list", "--identity", colleague)
	s.fails("lock you out", "team", "remove", keys["me"], "--identity", me)
	s.ok("team", "remove", keys["colleague"], "--identity", me)
	s.fails("", "list", "--identity", colleague)

	s.ok("start", "--identity", me)
	s.ok("set", "NEW", "--value", "new-value", "--commands", "printenv", "--identity", me)
	s.ok("exec", "--secret", "NEW", "--", "printenv", "NEW")

	s.env = []string{"VAULTY_PASSPHRASE=" + passphrase}
	s.ok("team", "remove", keys["me"], "--identity", me)
	s.ok("list")
}

func TestHTTPPortNeedsTokenFile(t *testing.T) {
	s := newSandbox(t)
	s.ok("init")
	s.ok("start")
	post := func(token string) int {
		req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/request", s.port), strings.NewReader(`{"action":"list"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	path := filepath.Join(s.home, ".config", "vaulty", "daemon.token")
	token, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0600 {
		t.Errorf("token mode %v", info.Mode())
	}
	if post("") != 401 || post(string(token)) != 200 {
		t.Error("the port should answer only to the token")
	}
}

func TestProxyCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"auth": r.Header.Get("Authorization")})
	}))
	defer srv.Close()
	s := newSandbox(t)
	s.ok("init")
	s.ok("set", "API", "--value", "api-value-123", "--domains", "127.0.0.1")
	s.ok("start")
	if out := s.ok("proxy", "GET", srv.URL, "--secret", "API"); !strings.Contains(out, "Bearer [VAULTY:API]") {
		t.Errorf("got %q", out)
	}
	s.fails("not in allowlist", "proxy", "GET", "https://other.example", "--secret", "API")
}

func TestAzureBackend(t *testing.T) {
	s := newSandbox(t)
	bin := filepath.Join(s.home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
*"secret list --vault-name=my-vault"*) echo '["DATABASE-URL"]' ;;
*"secret show --vault-name=my-vault --name=DATABASE-URL"*) printf '%s\n' '"line-one\nline-two\n"' ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "az"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	s.writeConfig("[backends.azure]\ntype = \"azure-key-vault\"\nazure_vault = \"my-vault\"\n")
	s.ok("init")
	s.ok("start")

	if out := s.ok("backend", "list"); !strings.Contains(out, "azure_vault=my-vault") {
		t.Errorf("backend list printed %q", out)
	}
	if out := s.ok("backend", "secrets", "azure"); out != "DATABASE-URL\n" {
		t.Errorf("backend secrets printed %q", out)
	}
	if out := s.ok("backend", "pull", "azure", "DATABASE-URL"); !strings.Contains(out, `stored as "DATABASE_URL"`) {
		t.Errorf("backend pull printed %q", out)
	}

	// Unusable until allowed, then an ordinary environment variable.
	s.fails("vaulty allow", "exec", "--secret", "DATABASE_URL", "--", "printenv", "DATABASE_URL")
	s.ok("allow", "DATABASE_URL", "--commands", "printenv,test")
	if out := s.ok("exec", "--secret", "DATABASE_URL", "--", "printenv", "DATABASE_URL"); !strings.Contains(out, "[VAULTY:DATABASE_URL]") {
		t.Errorf("exec printed %q", out)
	}
	s.ok("exec", "--secret", "DATABASE_URL", "--", "test", "$DATABASE_URL", "=", "line-one\nline-two\n")

	// Pulling again refreshes it, but a secret from elsewhere is not replaced
	// under a name the user didn't type.
	s.ok("backend", "pull", "azure", "DATABASE-URL")
	s.ok("remove", "DATABASE_URL", "--yes")
	s.ok("set", "DATABASE_URL", "--value", "set-by-hand", "--commands", "test")
	s.fails("--as DATABASE_URL", "backend", "pull", "azure", "DATABASE-URL")
	s.ok("exec", "--secret", "DATABASE_URL", "--", "test", "$DATABASE_URL", "=", "set-by-hand")
	s.ok("backend", "pull", "azure", "DATABASE-URL", "--as", "DATABASE_URL")
	s.ok("exec", "--secret", "DATABASE_URL", "--", "test", "$DATABASE_URL", "=", "line-one\nline-two\n")
}
