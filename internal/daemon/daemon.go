package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/djtouchette/vaulty/internal/audit"
	"github.com/djtouchette/vaulty/internal/executor"
	"github.com/djtouchette/vaulty/internal/fsutil"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/proxy"
	"github.com/djtouchette/vaulty/internal/vault"
)

// Daemon is the long-running process that holds secrets and serves requests.
type Daemon struct {
	vaults   map[string]*vault.Vault
	config   *policy.Config
	redactor *proxy.Redactor
	logger   *audit.Logger
	notifier *Notifier

	httpServer  *http.Server
	socketPath  string
	socketLn    net.Listener
	pidPath     string
	idleTimeout time.Duration
	idleTimer   *time.Timer
	mu          sync.Mutex // guards idleTimer

	// state guards vaults, config and redactor, which a reload replaces.
	state      sync.RWMutex
	vaultPaths map[string]string // vault name to absolute file path
	configPath string
}

// New creates a new daemon with the given vaults and config.
// The vaults map keys are vault names ("" for the default vault).
func New(vaults map[string]*vault.Vault, cfg *policy.Config) (*Daemon, error) {
	logPath := "~/.config/vaulty/audit.log"
	auditLogger, err := audit.NewLogger(logPath)
	if err != nil {
		return nil, fmt.Errorf("creating audit logger: %w", err)
	}

	idleTimeout := 8 * time.Hour
	if cfg.Vault.IdleTimeout != "" {
		if idleTimeout, err = time.ParseDuration(cfg.Vault.IdleTimeout); err != nil || idleTimeout <= 0 {
			return nil, fmt.Errorf("invalid idle_timeout %q: use a duration such as \"8h\"", cfg.Vault.IdleTimeout)
		}
	}

	paths := make(map[string]string, len(vaults))
	for name := range vaults {
		paths[name] = vault.AbsPath(vault.ResolveVaultPath(name, cfg.Vault.Path))
	}
	configPath := cfg.Path()
	if abs, err := filepath.Abs(configPath); err == nil && configPath != "" {
		configPath = abs
	}

	return &Daemon{
		vaultPaths:  paths,
		configPath:  configPath,
		vaults:      vaults,
		config:      cfg,
		redactor:    newRedactor(vaults),
		logger:      auditLogger,
		notifier:    NewNotifier(cfg.Vault.Notifications),
		socketPath:  cfg.Vault.Socket,
		pidPath:     pidFilePath(),
		idleTimeout: idleTimeout,
	}, nil
}

func newRedactor(vaults map[string]*vault.Vault) *proxy.Redactor {
	var sets []map[string]string
	for _, v := range vaults {
		sets = append(sets, v.Values())
	}
	return proxy.NewRedactor(sets...)
}

// SetDefaultVaultPath records which file the default vault was opened from,
// when it is not the one the config names (start --vault).
func (d *Daemon) SetDefaultVaultPath(path string) { d.vaultPaths[""] = vault.AbsPath(path) }

// getVault returns the vault for the given name ("" for default).
func (d *Daemon) getVault(name string) (*vault.Vault, error) {
	v, ok := d.vaults[name]
	if !ok {
		if name == "" {
			return nil, fmt.Errorf("default vault not loaded")
		}
		return nil, fmt.Errorf("vault %q not loaded — start the daemon with --vaults %s", name, name)
	}
	return v, nil
}

// Run starts the daemon and blocks until shutdown.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.zero()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/request", d.handleRequest)

	errCh := make(chan error, 2)

	// Start platform-specific socket listener (Unix socket on Unix, no-op on Windows)
	if d.socketPath != "" {
		ln, socketServer, err := StartSocketListener(d.socketPath, mux)
		if err != nil {
			return fmt.Errorf("listening on socket %s: %w", d.socketPath, err)
		}
		if ln != nil {
			d.socketLn = ln
			defer os.Remove(d.socketPath)
			defer socketServer.Close()
		}
	}

	// Start HTTP listener (works on all platforms)
	if d.config.Vault.HTTPPort > 0 {
		addr := fmt.Sprintf("127.0.0.1:%d", d.config.Vault.HTTPPort)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listening on %s (set http_port in vaulty.toml to another port, or 0 to turn it off): %w", addr, err)
		}
		if err := os.MkdirAll(filepath.Dir(d.pidPath), 0700); err != nil {
			return fmt.Errorf("creating config directory: %w", err)
		}
		token, err := newToken(filepath.Join(filepath.Dir(d.pidPath), filepath.Base(tokenPath())))
		if err != nil {
			return err
		}
		d.httpServer = &http.Server{
			Handler:           requireToken(token, mux),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			log.Printf("Listening on http://%s", addr)
			if err := d.httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
				errCh <- err
			}
		}()
		defer d.httpServer.Close()
	}

	// Set up idle timeout
	d.mu.Lock()
	d.idleTimer = time.NewTimer(d.idleTimeout)
	d.mu.Unlock()

	// Written last, so its presence means the daemon is reachable.
	if err := d.writePID(); err != nil {
		return err
	}
	defer os.Remove(d.pidPath)

	// Wait for shutdown signal (platform-specific)
	return WaitForSignal(ctx, d.idleTimer, errCh)
}

// zero clears the secrets from memory once nothing can ask for them.
func (d *Daemon) zero() {
	d.state.Lock()
	defer d.state.Unlock()
	for _, v := range d.vaults {
		v.Zero()
	}
	log.Println("Secrets cleared from memory.")
	d.logger.Close()
}

// requireToken guards the HTTP listener. A browser sends an Origin header with
// every cross-site request and names its own host after a DNS rebinding, so
// both are refused even with the token.
func requireToken(token string, next http.Handler) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if r.Header.Get("Origin") != "" || host != "127.0.0.1" && host != "localhost" {
			writeJSON(w, http.StatusForbidden, Response{Error: "requests from web pages are not allowed"})
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			writeJSON(w, http.StatusUnauthorized, Response{Error: "missing or wrong token: send the contents of ~/.config/vaulty/daemon.token as a bearer token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d *Daemon) resetIdle() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.idleTimer != nil {
		d.idleTimer.Reset(d.idleTimeout)
	}
}

func (d *Daemon) handleRequest(w http.ResponseWriter, r *http.Request) {
	d.resetIdle()

	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, Response{Error: "POST required"})
		return
	}

	// The body has to be read to its end for the server to notice a caller that
	// goes away, which is what stops its command.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, Response{Error: "reading request: " + err.Error()})
		return
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, Response{Error: "invalid request: " + err.Error()})
		return
	}

	var resp Response
	switch req.Action {
	case "proxy":
		resp = d.handleProxy(req)
	case "exec":
		resp = d.handleExec(r.Context(), req)
		d.resetIdle() // it may have run for longer than the idle timeout
	case "list":
		resp = d.handleList()
	case "ping":
		resp = Response{OK: true, PID: os.Getpid()}
	case "reload":
		resp = d.handleReload(req)
	default:
		resp = Response{Error: fmt.Sprintf("unknown action: %q", req.Action)}
	}

	status := http.StatusOK
	if resp.Error != "" {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, resp)
}

func (d *Daemon) handleProxy(req Request) Response {
	if req.Secret == "" {
		return Response{Error: "secret name required"}
	}
	if req.URL == "" {
		return Response{Error: "url required"}
	}
	if req.Method == "" {
		req.Method = "GET"
	}

	d.state.RLock()
	redactor := d.redactor
	sp := d.config.GetSecretPolicy(req.Secret)
	err := d.config.ValidateDomain(req.Secret, req.URL)
	var secretValue string
	if err == nil {
		secretValue, err = d.lookup(req.Vault, req.Secret)
	} else {
		d.denied(redactor, req.Secret, req.URL, err)
	}
	d.state.RUnlock()
	if err != nil {
		return Response{Error: err.Error()}
	}

	result, err := proxy.DoRequest(req.Method, req.URL, req.Headers, req.Body, secretValue, proxy.InjectMode(sp.InjectAs), sp.HeaderName, redactor)
	if err != nil {
		return Response{Error: err.Error()}
	}

	d.logger.LogProxy(req.Secret, req.Method, redactor.RedactString(req.URL), result.StatusCode)

	return Response{
		OK:      true,
		Status:  result.StatusCode,
		Headers: result.Headers,
		Body:    result.Body,
	}
}

func (d *Daemon) denied(redactor *proxy.Redactor, secret, target string, reason error) {
	target = redactor.RedactString(target)
	d.logger.LogDenied(secret, target, reason.Error())
	d.notifier.NotifyDenied(secret, target, reason.Error())
}

// lookup finds a secret's value in the requested vault, the one its policy
// names, or the default. The caller holds the state lock.
func (d *Daemon) lookup(vaultName, secret string) (string, error) {
	if vaultName == "" {
		vaultName = d.config.GetSecretPolicy(secret).Vault
	}
	v, err := d.getVault(vaultName)
	if err != nil {
		return "", err
	}
	val, ok := v.Get(secret)
	if !ok {
		return "", fmt.Errorf("secret %q not found", secret)
	}
	return val, nil
}

func (d *Daemon) handleExec(ctx context.Context, req Request) Response {
	cmd := policy.Command{Line: req.Command, Args: req.Args}
	if cmd.String() == "" {
		return Response{Error: "command required"}
	}

	names := req.Secrets
	if req.Secret != "" && len(names) == 0 {
		names = []string{req.Secret}
	}

	spec, redactor, err := d.prepareExec(req.Vault, &names, cmd)
	if err != nil {
		return Response{Error: err.Error()}
	}
	spec.WorkDir = req.WorkDir

	logged := redactor.RedactString(cmd.String())
	result, err := executor.Run(ctx, *spec, redactor)
	if err != nil {
		return Response{Error: err.Error()}
	}
	for _, name := range names {
		d.logger.LogExec(name, logged, result.ExitCode)
	}

	return Response{
		OK:       true,
		ExitCode: &result.ExitCode,
		Stdout:   result.Stdout,
		Stderr:   result.Stderr,
	}
}

// prepareExec checks policy and collects secrets under the state lock, which is
// released before the command runs so a long command does not block a reload.
func (d *Daemon) prepareExec(vaultName string, names *[]string, cmd policy.Command) (*executor.Spec, *proxy.Redactor, error) {
	d.state.RLock()
	defer d.state.RUnlock()

	*names = d.config.ExpandSecrets(*names)
	argv, denied, err := d.config.PlanCommand(*names, cmd)
	if err != nil {
		d.denied(d.redactor, denied, cmd.String(), err)
		return nil, nil, err
	}
	secrets := make(map[string]string, len(*names))
	for _, name := range *names {
		if secrets[name], err = d.lookup(vaultName, name); err != nil {
			return nil, nil, err
		}
	}
	return &executor.Spec{Line: cmd.Line, Argv: argv, Secrets: secrets}, d.redactor, nil
}

// handleReload re-reads one vault and the policy file.
//
// The policy file is writable by the agent, so a reload must not become a way
// to loosen a limit: the caller has to prove it can open the vault, which is
// the same bar as restarting the daemon.
func (d *Daemon) handleReload(req Request) Response {
	name, found := "", false
	for n, path := range d.vaultPaths {
		if path == req.VaultPath {
			name, found = n, true
			break
		}
	}
	if !found {
		return Response{Error: fmt.Sprintf("the running daemon has not loaded %s", req.VaultPath)}
	}

	var fresh *vault.Vault
	var err error
	if req.Identity != "" {
		fresh, err = vault.OpenWithIdentity(req.VaultPath, req.Identity)
	} else {
		fresh, err = vault.Open(req.VaultPath, req.Passphrase)
	}
	if err != nil {
		return Response{Error: err.Error()}
	}

	d.state.Lock()
	defer d.state.Unlock()
	if _, statErr := os.Stat(d.configPath); d.configPath != "" && statErr == nil {
		cfg, err := policy.LoadOrDefault(d.configPath)
		if err != nil {
			fresh.Zero()
			return Response{Error: err.Error()}
		}
		// Opening this vault proves nothing about the others, so the policies
		// of the secrets they hold stay as they are.
		for other, v := range d.vaults {
			if other == name {
				continue
			}
			for _, secret := range v.List() {
				if d.config.HasPolicy(secret) {
					cfg.SetSecretPolicy(secret, d.config.GetSecretPolicy(secret))
				} else {
					cfg.RemoveSecretPolicy(secret)
				}
			}
		}
		d.config = cfg
	}
	d.vaults[name].Zero()
	d.vaults[name] = fresh
	d.redactor = newRedactor(d.vaults)
	log.Printf("Reloaded %s", req.VaultPath)
	return Response{OK: true, ConfigPath: d.configPath}
}

func (d *Daemon) handleList() Response {
	d.state.RLock()
	defer d.state.RUnlock()
	var infos []SecretInfo
	for vaultName, v := range d.vaults {
		for _, name := range v.List() {
			sp := d.config.GetSecretPolicy(name)
			info := SecretInfo{
				Name:            name,
				Description:     sp.Description,
				AllowedDomains:  sp.AllowedDomains,
				AllowedCommands: sp.AllowedCommands,
				InjectAs:        sp.InjectAs,
			}
			if vaultName != "" {
				info.Vault = vaultName
			}
			infos = append(infos, info)
		}
	}
	return Response{
		OK:         true,
		SecretList: infos,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (d *Daemon) writePID() error {
	dir := filepath.Dir(d.pidPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating pid directory: %w", err)
	}
	data, err := json.Marshal(State{PID: os.Getpid(), Socket: d.socketPath, Port: d.config.Vault.HTTPPort})
	if err != nil {
		return err
	}
	return fsutil.WriteSecretFile(d.pidPath, data)
}

func pidFilePath() string {
	return filepath.Join(configDir(), "vaulty.pid")
}
