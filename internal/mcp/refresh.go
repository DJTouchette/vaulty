package mcp

import (
	"log"
	"os"
	"time"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/proxy"
	"github.com/djtouchette/vaulty/internal/vault"
)

// refresher notices that the vault file changed, so a secret added while the
// server runs can be used without restarting the client.
type refresher struct {
	path  string
	open  func() (*vault.Vault, *policy.Config, error)
	size  int64
	mtime time.Time
}

// ReloadFrom makes the handler reopen the vault whenever the file at path
// changes.
func (h *Handler) ReloadFrom(path string, open func() (*vault.Vault, *policy.Config, error)) {
	h.refresh = &refresher{path: path, open: open}
	h.refresh.changed()
}

func (r *refresher) changed() bool {
	info, err := os.Stat(r.path)
	if err != nil || info.Size() == r.size && info.ModTime().Equal(r.mtime) {
		return false
	}
	r.size, r.mtime = info.Size(), info.ModTime()
	return true
}

// reloadIfChanged takes the changed vault and policies.
//
// The agent can write to the policy file, so an edit there must not let it use
// a secret in a new way unseen: when a policy got wider, or is new, the user is
// asked about each use whatever auto_approve says, until the server restarts.
func (h *Handler) reloadIfChanged() {
	if h.refresh == nil || !h.refresh.changed() {
		return
	}
	fresh, cfg, err := h.refresh.open()
	if err != nil {
		log.Printf("vault changed but could not be reopened: %v", err)
		return
	}
	for name, sp := range cfg.Secrets {
		if !h.config.HasPolicy(name) || h.config.GetSecretPolicy(name).Loosens(sp) || !h.config.GetSecretPolicy(name).AutoApprove {
			sp.AutoApprove = false
			cfg.Secrets[name] = sp
		}
	}
	h.config.Secrets = cfg.Secrets // shared with the resource handler
	h.vault.ReplaceWith(fresh)
	h.redactor = proxy.NewRedactor(h.vault.Values())
}
