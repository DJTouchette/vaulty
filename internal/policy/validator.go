package policy

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// requirePolicy returns a secret's policy, or an error when it has none. A
// secret nobody has written a policy for (a fresh import, or one whose policy
// lives in another config file) is unusable rather than unlimited. An entry
// with no limits, [secrets.NAME] on its own, still allows everything.
func (c *Config) requirePolicy(name string) (SecretPolicy, error) {
	sp, ok := c.Secrets[name]
	if !ok {
		return sp, fmt.Errorf("secret %s has no policy: allow a use with 'vaulty allow %s --domains <host>' or '--commands <program>'", name, name)
	}
	return sp, nil
}

// HasPolicy reports whether the secret has an entry in the config.
func (c *Config) HasPolicy(name string) bool {
	_, ok := c.Secrets[name]
	return ok
}

// ValidateDomain checks whether the secret may be sent to targetURL.
//
// Entries in allowed_domains match the host exactly. "host:port" also fixes the
// port. "http://host" allows plain HTTP, which is otherwise only allowed to
// this machine, because the secret would cross the network unencrypted.
func (c *Config) ValidateDomain(secretName, targetURL string) error {
	sp, err := c.requirePolicy(secretName)
	if err != nil {
		return err
	}

	parsed, err := url.Parse(targetURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	host, scheme := parsed.Hostname(), strings.ToLower(parsed.Scheme)
	if host == "" || scheme != "http" && scheme != "https" {
		return fmt.Errorf("invalid URL %q: need http(s)://host/...", targetURL)
	}
	plainOK := scheme == "https" || isLoopback(host)

	if len(sp.AllowedDomains) == 0 {
		if len(sp.AllowedCommands) > 0 {
			return fmt.Errorf("domain %q not in allowlist for secret %s: it is limited to the commands %s (add allowed_domains to its policy to use it in requests)",
				host, secretName, strings.Join(sp.AllowedCommands, ", "))
		}
		if !plainOK {
			return plainHTTPError(secretName, host)
		}
		return nil
	}

	matched := false
	for _, allowed := range sp.AllowedDomains {
		entryScheme, rest, hasScheme := strings.Cut(allowed, "://")
		if !hasScheme {
			rest = allowed
		}
		entryHost, entryPort := strings.TrimSuffix(rest, "/"), ""
		if h, p, err := net.SplitHostPort(entryHost); err == nil {
			entryHost, entryPort = h, p
		}
		if !strings.EqualFold(host, strings.Trim(entryHost, "[]")) || entryPort != "" && entryPort != portOf(parsed) {
			continue
		}
		matched = true
		if plainOK || hasScheme && strings.EqualFold(entryScheme, "http") {
			return nil
		}
	}
	if matched {
		return plainHTTPError(secretName, host)
	}
	return fmt.Errorf("domain %q not in allowlist for secret %s (allowed: %s)",
		host, secretName, strings.Join(sp.AllowedDomains, ", "))
}

func plainHTTPError(secret, host string) error {
	return fmt.Errorf("refusing to send secret %s to %s over plain HTTP: use https, or add \"http://%s\" to its allowed_domains", secret, host, host)
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return "443"
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// ValidateCommand checks whether the secret may be given to a command line.
func (c *Config) ValidateCommand(secretName, command string) error {
	_, _, err := c.PlanCommand([]string{secretName}, Command{Line: command})
	return err
}
