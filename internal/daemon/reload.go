package daemon

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/vault"
)

// A reload makes the daemon read a vault file again, along with some or all of
// the policy file. The agent can write to the policy file, so whoever asks has
// to prove they can open the vault.
//
// The daemon can't be trusted either: the agent could run its own and point the
// PID file at it. So the caller never sends what opens the vault. The daemon
// encrypts a random challenge the way the vault is encrypted, and the caller
// returns a hash that needs the decrypted challenge. The hash also covers what
// is being asked for, so it can't be reused for anything else.

// Source says where a loaded vault came from and what opens it.
type Source struct {
	Path       string
	Passphrase string
	Identity   string // age identity file, instead of a passphrase
}

func (s Source) open() (*vault.Vault, error) {
	if s.Identity != "" {
		return vault.OpenWithIdentity(s.Path, s.Identity)
	}
	return vault.Open(s.Path, s.Passphrase)
}

// SetSource records how to reopen a vault. Without it the vault can't be
// reloaded.
func (d *Daemon) SetSource(vaultName string, src Source) {
	src.Path = vault.AbsPath(src.Path)
	d.sources[vaultName] = src
}

// challengeFormat keeps a hostile daemon from using callers to decrypt other
// things, such as the vault itself.
var challengeFormat = regexp.MustCompile(`^vaulty-reload:[0-9a-f]{64}$`)

func newChallenge(src Source) (plain string, sealed []byte, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	plain = "vaulty-reload:" + hex.EncodeToString(raw)
	if src.Identity != "" {
		sealed, err = vault.EncryptForIdentity(src.Identity, []byte(plain))
	} else {
		sealed, err = vault.Encrypt(src.Passphrase, []byte(plain))
	}
	return plain, sealed, err
}

func reloadProof(challenge string, req Request) string {
	scope, _ := json.Marshal([]any{req.VaultPath, req.ReloadAll, req.Secrets})
	mac := hmac.New(sha256.New, []byte(challenge))
	mac.Write(scope)
	return hex.EncodeToString(mac.Sum(nil))
}

// Reload asks the daemon to read the vault again, with the policies of the
// named secrets, or of all of them. It returns what changed in the policies.
func (c *Client) Reload(src Source, all bool, names []string) (*Response, error) {
	req := Request{Action: "reload", VaultPath: vault.AbsPath(src.Path), ReloadAll: all, Secrets: names}
	resp, err := c.Send(req)
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	var plain []byte
	if src.Identity != "" {
		plain, err = vault.DecryptWithIdentity(src.Identity, resp.Challenge)
	} else {
		plain, err = vault.Decrypt(src.Passphrase, resp.Challenge)
	}
	if err != nil {
		return nil, fmt.Errorf("the daemon opened this vault with a different key: %w", err)
	}
	if !challengeFormat.Match(plain) {
		return nil, errors.New("whatever is answering for the daemon sent something that is not a challenge")
	}
	req.Proof = reloadProof(string(plain), req)
	if resp, err = c.Send(req); err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	return resp, nil
}

func (d *Daemon) handleReload(req Request) Response {
	d.reloading.Lock()
	defer d.reloading.Unlock()

	name, found := "", false
	for n, src := range d.sources {
		if src.Path == req.VaultPath {
			name, found = n, true
			break
		}
	}
	if !found {
		return Response{Error: fmt.Sprintf("the running daemon has not loaded %s", req.VaultPath)}
	}
	src := d.sources[name]

	if req.Proof == "" {
		plain, sealed, err := newChallenge(src)
		if err != nil {
			return Response{Error: "preparing reload: " + err.Error()}
		}
		d.challenge = plain
		return Response{OK: true, Challenge: sealed}
	}
	challenge := d.challenge
	d.challenge = "" // good for one attempt
	if challenge == "" || !hmac.Equal([]byte(reloadProof(challenge, req)), []byte(req.Proof)) {
		return Response{Error: "reload refused: the caller did not show that it can open the vault"}
	}

	fresh, err := src.open()
	if err != nil {
		return Response{Error: err.Error()}
	}
	var changes []string
	cfg := d.config
	if _, statErr := os.Stat(d.configPath); d.configPath != "" && statErr == nil && (req.ReloadAll || len(req.Secrets) > 0) {
		file, err := policy.LoadOrDefault(d.configPath)
		if err != nil {
			fresh.Zero()
			return Response{Error: err.Error()}
		}
		cfg, changes = d.mergePolicies(name, file, req)
	}

	d.state.Lock()
	defer d.state.Unlock()
	d.vaults[name].Zero()
	d.vaults[name] = fresh
	d.config = cfg
	d.redactor = newRedactor(d.vaults)
	log.Printf("Reloaded %s", req.VaultPath)
	return Response{OK: true, ConfigPath: d.configPath, Changes: changes}
}

// mergePolicies returns the config with the requested policies taken from file.
// Opening this vault proves nothing about the others, so the policies of
// secrets they hold stay as they are.
func (d *Daemon) mergePolicies(vaultName string, file *policy.Config, req Request) (*policy.Config, []string) {
	names := req.Secrets
	if req.ReloadAll {
		names = slices.Concat(slices.Collect(maps.Keys(file.Secrets)), slices.Collect(maps.Keys(d.config.Secrets)))
	}
	slices.Sort(names)

	cfg := *d.config
	cfg.Secrets = maps.Clone(d.config.Secrets)
	if cfg.Secrets == nil {
		cfg.Secrets = map[string]policy.SecretPolicy{}
	}
	var changes []string
	for _, secret := range slices.Compact(names) {
		if d.heldByOther(vaultName, secret) {
			continue
		}
		before := d.config.Describe(secret)
		if sp, ok := file.Secrets[secret]; ok {
			cfg.Secrets[secret] = sp
		} else {
			delete(cfg.Secrets, secret)
		}
		if after := file.Describe(secret); after != before {
			changes = append(changes, strings.Join([]string{secret + ":", before, "->", after}, " "))
		}
	}
	return &cfg, changes
}

func (d *Daemon) heldByOther(vaultName, secret string) bool {
	for other, v := range d.vaults {
		if other != vaultName && v.Has(secret) {
			return true
		}
	}
	return false
}
