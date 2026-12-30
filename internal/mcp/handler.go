package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/djtouchette/vaulty/internal/audit"
	"github.com/djtouchette/vaulty/internal/executor"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/proxy"
	"github.com/djtouchette/vaulty/internal/vault"
)

// Handler processes MCP tool calls using the vault, config, and redactor.
type Handler struct {
	vault    *vault.Vault
	config   *policy.Config
	redactor *proxy.Redactor
	logger   *audit.Logger

	// confirm asks the person at the client a yes/no question. It is nil until a
	// server is attached.
	confirm func(message string) (bool, error)

	// during runs a command so that the client can still stop it.
	during func(func(context.Context))

	// refresh reopens the vault and policy after either changed on disk.
	refresh *refresher
}

// NewHandler creates a new MCP handler.
func NewHandler(v *vault.Vault, cfg *policy.Config, logger *audit.Logger) *Handler {
	return &Handler{
		vault:    v,
		config:   cfg,
		redactor: proxy.NewRedactor(v.Values()),
		logger:   logger,
	}
}

// HandleToolCall dispatches a tool call by name.
func (h *Handler) HandleToolCall(name string, args json.RawMessage) (string, error) {
	h.reloadIfChanged()
	switch name {
	case "vaulty_request":
		return h.handleRequest(args)
	case "vaulty_exec":
		return h.handleExec(args)
	case "vaulty_list":
		return h.handleList()
	case "vaulty_list_services":
		return h.handleListServices()
	case "vaulty_check_access":
		return h.handleCheckAccess(args)
	case "vaulty_secret_metadata":
		return h.handleSecretMetadata()
	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}
}

func (h *Handler) handleRequest(args json.RawMessage) (string, error) {
	var params struct {
		Method     string            `json:"method"`
		URL        string            `json:"url"`
		SecretName string            `json:"secret_name"`
		Headers    map[string]string `json:"headers"`
		Body       string            `json:"body"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	loggedURL := h.redactor.RedactString(params.URL)

	if err := h.config.ValidateDomain(params.SecretName, params.URL); err != nil {
		h.logger.LogDenied(params.SecretName, loggedURL, err.Error())
		return "", err
	}
	secretValue, ok := h.vault.Get(params.SecretName)
	if !ok {
		return "", fmt.Errorf("secret %q not found", params.SecretName)
	}
	var details strings.Builder
	fmt.Fprintf(&details, "%s %s", params.Method, params.URL)
	for _, k := range slices.Sorted(maps.Keys(params.Headers)) {
		fmt.Fprintf(&details, "\n%s: %s", k, params.Headers[k])
	}
	if params.Body != "" {
		fmt.Fprintf(&details, "\n\n%s", params.Body)
	}
	if err := h.approve([]string{params.SecretName}, details.String()); err != nil {
		return "", err
	}

	sp := h.config.GetSecretPolicy(params.SecretName)
	result, err := proxy.DoRequest(params.Method, params.URL, params.Headers, params.Body, secretValue, proxy.InjectMode(sp.InjectAs), sp.HeaderName, h.redactor)
	if err != nil {
		h.logger.LogFailed("proxy", params.SecretName, loggedURL, err)
		return "", err
	}
	h.logger.LogProxy(params.SecretName, params.Method, loggedURL, result.StatusCode)

	var sb strings.Builder
	fmt.Fprintf(&sb, "HTTP %d\n", result.StatusCode)
	for _, k := range slices.Sorted(maps.Keys(result.Headers)) {
		fmt.Fprintf(&sb, "%s: %s\n", k, result.Headers[k])
	}
	sb.WriteString("\n")
	sb.WriteString(result.Body)
	return sb.String(), nil
}

func (h *Handler) handleExec(args json.RawMessage) (string, error) {
	var params struct {
		Command    string   `json:"command"`
		Secrets    []string `json:"secrets"`
		WorkingDir string   `json:"working_dir"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(params.Command) == "" {
		return "", fmt.Errorf("command is required")
	}
	if len(params.Secrets) == 0 {
		return "", fmt.Errorf("at least one secret is required")
	}
	logged := h.redactor.RedactString(params.Command)

	names := h.config.ExpandSecrets(params.Secrets)
	argv, denied, err := h.config.PlanCommand(names, policy.Command{Line: params.Command})
	if err != nil {
		h.logger.LogDenied(denied, logged, err.Error())
		return "", err
	}
	secrets := make(map[string]string, len(names))
	for _, name := range names {
		val, ok := h.vault.Get(name)
		if !ok {
			return "", fmt.Errorf("secret %q not found", name)
		}
		secrets[name] = val
	}
	action := params.Command
	if params.WorkingDir != "" {
		action += "\n\nin " + params.WorkingDir
	}
	if err := h.approve(names, action); err != nil {
		return "", err
	}

	var result *executor.Result
	h.during(func(ctx context.Context) {
		result, err = executor.Run(ctx, executor.Spec{
			Line: params.Command, Argv: argv, Secrets: secrets, WorkDir: params.WorkingDir,
		}, h.redactor)
	})
	if err != nil {
		for _, name := range names {
			h.logger.LogFailed("exec", name, logged, err)
		}
		return "", err
	}
	for _, name := range names {
		h.logger.LogExec(name, logged, result.ExitCode)
	}

	var sb strings.Builder
	sb.WriteString(result.Stdout)
	if result.Stderr != "" {
		fmt.Fprintf(&sb, "\n[stderr]\n%s", result.Stderr)
	}
	fmt.Fprintf(&sb, "\n[exit code: %d]", result.ExitCode)
	return sb.String(), nil
}

const maxPromptLength = 4000

// approve asks the person at the client before a secret is used, unless every
// secret involved has auto_approve. The question goes from the server to the
// client's own prompt, so the agent neither sees nor answers it.
func (h *Handler) approve(names []string, action string) error {
	if !slices.ContainsFunc(names, func(n string) bool { return !h.config.GetSecretPolicy(n).AutoApprove }) {
		return nil
	}
	list := strings.Join(names, ", ")
	action = h.redactor.RedactString(action)
	if shown := []rune(action); len(shown) > maxPromptLength {
		// Asking about something partly hidden would not be asking.
		return fmt.Errorf("this is too long to show the user for approval (%d characters, limit %d): put the content in a file, or have them set auto_approve", len(shown), maxPromptLength)
	}
	if h.confirm == nil {
		return errCannotAsk
	}
	ok, err := h.confirm(fmt.Sprintf("Allow the agent to use %s for this?\n\n%s", list, action))
	if err != nil {
		h.logger.LogDenied(list, action, err.Error())
		return err
	}
	if !ok {
		h.logger.LogApproval(list, action, "denied")
		return fmt.Errorf("the user declined this use of %s; do not retry it without asking them", list)
	}
	h.logger.LogApproval(list, action, "approved")
	return nil
}

func (h *Handler) handleList() (string, error) {
	names := h.vault.List()
	if len(names) == 0 {
		return "No secrets configured.", nil
	}

	var sb strings.Builder
	for _, name := range names {
		sp := h.config.GetSecretPolicy(name)
		fmt.Fprintf(&sb, "- %s", name)
		if sp.Description != "" {
			fmt.Fprintf(&sb, ": %s", sp.Description)
		}
		if len(sp.AllowedDomains) > 0 {
			fmt.Fprintf(&sb, " (domains: %s)", strings.Join(sp.AllowedDomains, ", "))
		}
		if len(sp.AllowedCommands) > 0 {
			fmt.Fprintf(&sb, " (commands: %s)", strings.Join(sp.AllowedCommands, ", "))
		}
		sb.WriteString("\n")
	}

	return sb.String(), nil
}

// T-151: Discovery tools

func (h *Handler) handleListServices() (string, error) {
	if h.config.Secrets == nil || len(h.config.Secrets) == 0 {
		return "No services configured.", nil
	}

	var sb strings.Builder
	for name, sp := range h.config.Secrets {
		fmt.Fprintf(&sb, "- %s\n", name)
		if sp.Description != "" {
			fmt.Fprintf(&sb, "  Description: %s\n", sp.Description)
		}
		if len(sp.AllowedDomains) > 0 {
			fmt.Fprintf(&sb, "  Domains: %s\n", strings.Join(sp.AllowedDomains, ", "))
		}
		if sp.InjectAs != "" {
			fmt.Fprintf(&sb, "  Injection: %s\n", sp.InjectAs)
		}
		if sp.HeaderName != "" {
			fmt.Fprintf(&sb, "  Header: %s\n", sp.HeaderName)
		}
		if len(sp.AllowedCommands) > 0 {
			fmt.Fprintf(&sb, "  Commands: %s\n", strings.Join(sp.AllowedCommands, ", "))
		}
		if sp.AutoApprove {
			fmt.Fprintf(&sb, "  Auto-approve: yes\n")
		}
	}
	return sb.String(), nil
}

func (h *Handler) handleCheckAccess(args json.RawMessage) (string, error) {
	var params struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if params.URL == "" {
		return "", fmt.Errorf("url is required")
	}

	parsed, err := url.Parse(params.URL)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	host := parsed.Hostname()

	var matches []string
	for _, name := range h.vault.List() {
		if h.config.ValidateDomain(name, params.URL) != nil {
			continue
		}
		if len(h.config.GetSecretPolicy(name).AllowedDomains) == 0 {
			name += " (no limits set)"
		}
		matches = append(matches, name)
	}

	if len(matches) == 0 {
		return fmt.Sprintf("No secrets have access to %s. Check your vaulty.toml allowed_domains configuration.", host), nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Secrets with access to %s:\n", host)
	for _, m := range matches {
		fmt.Fprintf(&sb, "- %s\n", m)
	}
	return sb.String(), nil
}

func (h *Handler) handleSecretMetadata() (string, error) {
	names := h.vault.List()
	if len(names) == 0 {
		return "No secrets stored.", nil
	}

	var sb strings.Builder
	for _, name := range names {
		sp := h.config.GetSecretPolicy(name)
		fmt.Fprintf(&sb, "- %s\n", name)
		if sp.Description != "" {
			fmt.Fprintf(&sb, "  Description: %s\n", sp.Description)
		}
		if len(sp.AllowedDomains) > 0 {
			fmt.Fprintf(&sb, "  Domains: %s\n", strings.Join(sp.AllowedDomains, ", "))
		}
		if len(sp.AllowedCommands) > 0 {
			fmt.Fprintf(&sb, "  Commands: %s\n", strings.Join(sp.AllowedCommands, ", "))
		}
		if sp.InjectAs != "" {
			fmt.Fprintf(&sb, "  Injection: %s\n", sp.InjectAs)
		}
		if sp.AutoApprove {
			fmt.Fprintf(&sb, "  Auto-approve: yes\n")
		}
	}
	return sb.String(), nil
}
