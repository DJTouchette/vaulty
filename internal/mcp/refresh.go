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

// reloadIfChanged takes new and changed values from the vault. From the policy
// file it takes only entries for secrets that had none: the agent can write to
// that file, so an edit must not loosen a limit this server already enforces,
// or skip the user's approval. Those changes apply when the server restarts.
func (h *Handler) reloadIfChanged() {
	if h.refresh == nil || !h.refresh.changed() {
		return
	}
	fresh, cfg, err := h.refresh.open()
	if err != nil {
		log.Printf("vault changed but could not be reopened: %v", err)
		return
	}
	for _, name := range fresh.List() {
		if !h.config.HasPolicy(name) && cfg.HasPolicy(name) {
			sp := cfg.GetSecretPolicy(name)
			sp.AutoApprove = false
			h.config.SetSecretPolicy(name, sp)
		}
	}
	h.vault.ReplaceWith(fresh)
	h.redactor = proxy.NewRedactor(h.vault.Values())
}
