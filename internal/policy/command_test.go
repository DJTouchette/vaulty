package policy

import (
	"runtime"
	"strings"
	"testing"
)

func cfgWith(name string, sp SecretPolicy) *Config {
	return &Config{Secrets: map[string]SecretPolicy{name: sp}}
}

func TestCommandAllowlist(t *testing.T) {
	c := cfgWith("DB", SecretPolicy{AllowedCommands: []string{"psql", "prisma", "aws s3", "/opt/tools/dump"}})
	for line, want := range map[string]bool{
		`psql $DB -c "select 1; select 2"`:  true,
		`psql ${DB}`:                        true,
		`psql -c 'select $1'`:               true,
		`npx prisma migrate deploy`:         true,
		`npx -y prisma@5.1.0 migrate`:       true,
		`pnpm exec prisma generate`:         true,
		`npm exec -- prisma generate`:       true,
		`aws s3 ls`:                         true,
		`/opt/tools/dump --all`:             true,
		`aws iam list-users`:                false,
		`echo psql $DB`:                     false,
		`echo $DB`:                          false,
		`$DB psql`:                          false,
		`./psql $DB`:                        false,
		`/tmp/psql $DB`:                     false,
		`/tmp/npx psql`:                     false,
		`psqlx $DB`:                         false,
		`psql $DB; echo $DB`:                false,
		`psql $DB && echo $DB`:              false,
		`psql $DB | tee out`:                false,
		`psql $DB > out`:                    false,
		"psql\necho $DB":                    false,
		"psql `echo $DB`":                   false,
		`psql $(echo $DB)`:                  false,
		`psql "$(echo $DB)"`:                false,
		`psql $HOME`:                        false,
		`PATH=/tmp psql $DB`:                false,
		`psql *`:                            false,
		`psql 'unclosed`:                    false,
		`npx --package evil prisma`:         false,
		`npx prisma@npm:evil migrate`:       false,
		`npx prisma@file:/tmp/evil migrate`: false,
		`npx -y prisma@.`:                   false,
		`npx -y prisma@..`:                  false,
		`npx prisma@~5.1 migrate`:           true,
		`uv run -s prisma`:                  false,
		`uv run prisma`:                     false,
		`pipx run prisma`:                   false,
		`yarn prisma`:                       false,
		`npm run prisma`:                    false,
		`npx echo prisma`:                   false,
		``:                                  false,
	} {
		if err := c.ValidateCommand("DB", line); (err == nil) != want {
			t.Errorf("%q: allowed = %v, want %v (%v)", line, err == nil, want, err)
		}
	}
}

func TestPlanCommandArguments(t *testing.T) {
	c := cfgWith("DB", SecretPolicy{AllowedCommands: []string{"psql"}})
	values := map[string]string{"DB": "it's; a \"value\" $HOME"}
	expand := func(cmd Command) []string {
		t.Helper()
		argv, _, err := c.PlanCommand([]string{"DB"}, cmd)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range argv {
			out = append(out, w.Expand(values))
		}
		return out
	}
	want := "psql|" + values["DB"] + "|-c|select 'a b'|"
	line := `psql "$DB" -c "select 'a b'" ''`
	if got := strings.Join(expand(Command{Line: line}), "|"); got != want {
		t.Errorf("line: got %q, want %q", got, want)
	}
	args := Command{Args: []string{"psql", "$DB", "-c", "select 'a b'", ""}}
	if got := strings.Join(expand(args), "|"); got != want {
		t.Errorf("args: got %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		if got := expand(Command{Line: `psql a\ b "c\"d" '\$DB' \$DB`}); strings.Join(got, "|") != `psql|a b|c"d|\$DB|$DB` {
			t.Errorf("escapes: %q", got)
		}
	}
}

func TestValuesAreNotPastedIntoScripts(t *testing.T) {
	c := cfgWith("T", SecretPolicy{})
	argv, _, err := c.PlanCommand([]string{"T"}, Command{Args: []string{"/bin/sh", "-c", "echo $T"}})
	if err != nil || argv[2].Expand(map[string]string{"T": "'; rm -rf x"}) != "echo $T" {
		t.Errorf("argv = %v, err = %v", argv, err)
	}
}

func TestUnlimitedSecretUsesShell(t *testing.T) {
	c := cfgWith("T", SecretPolicy{})
	argv, _, err := c.PlanCommand([]string{"T"}, Command{Line: "a | b"})
	if err != nil || argv != nil {
		t.Errorf("argv = %v, err = %v; want the shell", argv, err)
	}
}

func TestOneLimitedSecretLimitsTheWholeCommand(t *testing.T) {
	c := &Config{Secrets: map[string]SecretPolicy{"FREE": {}, "DB": {AllowedCommands: []string{"psql"}}}}
	if _, denied, err := c.PlanCommand([]string{"FREE", "DB"}, Command{Line: "sh -c 'echo $DB'"}); err == nil || denied != "DB" {
		t.Errorf("denied = %q, err = %v", denied, err)
	}
}

func TestKindsOfUseDoNotMix(t *testing.T) {
	if err := cfgWith("K", SecretPolicy{AllowedDomains: []string{"a.example"}}).ValidateCommand("K", "env"); err == nil {
		t.Error("a secret limited to domains must not reach commands")
	}
	if err := cfgWith("K", SecretPolicy{AllowedCommands: []string{"psql"}}).ValidateDomain("K", "https://a.example"); err == nil {
		t.Error("a secret limited to commands must not reach requests")
	}
	empty := &Config{}
	if empty.ValidateCommand("K", "env") == nil || empty.ValidateDomain("K", "https://a.example") == nil {
		t.Error("a secret with no policy must not be usable")
	}
}

func TestDomainRules(t *testing.T) {
	c := cfgWith("K", SecretPolicy{AllowedDomains: []string{"api.example.com", "ports.example.com:8443", "http://plain.example.com", "127.0.0.1"}})
	for url, want := range map[string]bool{
		"https://api.example.com/x":             true,
		"https://API.example.com:8443/x":        true,
		"http://api.example.com/x":              false,
		"https://api.example.com.evil.example/": false,
		"https://api.example.com@evil.example/": false,
		"https://ports.example.com:8443/":       true,
		"https://ports.example.com/":            false,
		"http://plain.example.com/":             true,
		"http://127.0.0.1:3000/":                true,
		"ftp://api.example.com/":                false,
		"file:///etc/passwd":                    false,
	} {
		if err := c.ValidateDomain("K", url); (err == nil) != want {
			t.Errorf("%s: allowed = %v, want %v (%v)", url, err == nil, want, err)
		}
	}
}
