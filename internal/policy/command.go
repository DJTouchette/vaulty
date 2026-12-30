package policy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// Command is what a caller wants to run: either a single shell line or an
// argument list. Args wins when both are set.
type Command struct {
	Line string
	Args []string
}

func (c Command) String() string {
	if len(c.Args) == 0 {
		return c.Line
	}
	quoted := make([]string, len(c.Args))
	for i, a := range c.Args {
		quoted[i] = a
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\;&|<>()`*?[]#~") {
			quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(quoted, " ")
}

// Word is one argument, which may refer to injected secrets by name. The
// values are only filled in when the command is about to run.
type Word []segment

type segment struct {
	text string
	ref  bool // text names a secret
}

// Expand replaces each secret reference with its value.
func (w Word) Expand(values map[string]string) string {
	var b strings.Builder
	for _, s := range w {
		if s.ref {
			b.WriteString(values[s.text])
		} else {
			b.WriteString(s.text)
		}
	}
	return b.String()
}

// literal returns the word's text when it contains no secret reference.
func (w Word) literal() (string, bool) {
	var b strings.Builder
	for _, s := range w {
		if s.ref {
			return "", false
		}
		b.WriteString(s.text)
	}
	return b.String(), true
}

// ExpandSecrets returns names plus the secrets their policies inject alongside
// them (also_inject), without duplicates.
func (c *Config) ExpandSecrets(names []string) []string {
	var out []string
	add := func(n string) {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, n := range names {
		add(n)
	}
	for _, n := range names {
		for _, extra := range c.GetSecretPolicy(n).AlsoInject {
			add(extra)
		}
	}
	return out
}

// isCompanion reports whether another of the secrets being used injects name
// alongside itself. That secret's limits then cover both.
func (c *Config) isCompanion(name string, names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		return n != name && slices.Contains(c.GetSecretPolicy(n).AlsoInject, name)
	})
}

// PlanCommand decides whether cmd may use the named secrets, and how it runs.
//
// It returns the arguments to run directly, or nil when the line should go to a
// shell. A secret limited to certain commands never reaches a shell: a shell
// line can run anything after the allowed program, so the line is split into
// arguments here and anything that needs a shell is refused.
//
// denied names the secret whose policy refused the command.
func (c *Config) PlanCommand(names []string, cmd Command) (argv []Word, denied string, err error) {
	limitedBy := ""
	for _, name := range names {
		sp, err := c.requirePolicy(name)
		if err != nil {
			if c.isCompanion(name, names) {
				continue // listing it in also_inject is the permission
			}
			return nil, name, err
		}
		if len(sp.AllowedCommands) == 0 && len(sp.AllowedDomains) > 0 {
			return nil, name, fmt.Errorf("command not in allowlist for secret %s: it is limited to HTTP requests to %s (add allowed_commands to its policy to use it in commands)",
				name, strings.Join(sp.AllowedDomains, ", "))
		}
		if len(sp.AllowedCommands) > 0 && limitedBy == "" {
			limitedBy = name
		}
	}

	switch {
	case len(cmd.Args) > 0:
		expand := names
		if shells[programName(filepath.Base(cmd.Args[0]))] {
			expand = nil // it reads them from its environment; pasted into a script, a value would be parsed as code
		}
		for _, a := range cmd.Args {
			argv = append(argv, expandArg(a, expand))
		}
	case limitedBy == "":
		return nil, "", nil
	default:
		if argv, err = splitLine(cmd.Line, names); err != nil {
			return nil, limitedBy, fmt.Errorf("command not in allowlist for secret %s: %w", limitedBy, err)
		}
	}

	for _, name := range names {
		allowed := c.GetSecretPolicy(name).AllowedCommands
		if len(allowed) > 0 && !commandAllowed(argv, allowed) {
			return nil, name, fmt.Errorf("command not in allowlist for secret %s (allowed: %s)", name, strings.Join(allowed, ", "))
		}
	}
	return argv, "", nil
}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true, "ksh": true, "cmd": true, "powershell": true, "pwsh": true}

// launchers run a program from a project's dependencies, named in their
// arguments. The value lists the subcommands that do so; an empty string means
// the launcher needs none.
//
// Launchers that also run a file or directory of that name in the current
// directory (uv run, pipx run), or a script the project defines (yarn NAME,
// poetry run, pipenv run), are left out: anyone who can write a file there would
// decide what runs. A user can still allow one in full, such as "uv run prisma".
var launchers = map[string][]string{
	"npx": {""}, "bunx": {""}, "pnpx": {""}, "uvx": {""},
	"npm": {"exec"}, "pnpm": {"exec", "dlx"}, "yarn": {"exec", "dlx"}, "bun": {"x"}, "bundle": {"exec"},
}

// launcherFlags mean the same, or nothing, to every launcher and cannot change
// which program it runs. Others can (npx --package, npm exec --call).
var launcherFlags = map[string]bool{"--": true, "-y": true, "--yes": true, "--no": true, "--no-install": true}

// packageVersion matches a plain version or tag. Other specifiers, such as
// prisma@npm:other, prisma@file:./x or prisma@., name a different package.
var packageVersion = regexp.MustCompile(`^(.+)@[\^~]?\w[\w.+-]*$`)

func commandAllowed(argv []Word, allowed []string) bool {
	var words []string
	for _, w := range argv {
		text, ok := w.literal()
		if !ok {
			break // a secret's value can never be what makes a command allowed
		}
		words = append(words, text)
	}
	if len(words) == 0 {
		return false
	}
	if startsWithAny(words, allowed) {
		return true
	}

	subs, ok := launchers[programName(words[0])]
	if !ok || strings.ContainsAny(words[0], `/\`) {
		return false
	}
	rest := words[1:]
	for _, sub := range subs {
		target := rest
		if sub != "" {
			if len(rest) == 0 || rest[0] != sub {
				continue
			}
			target = rest[1:]
		}
		for len(target) > 0 && launcherFlags[target[0]] {
			target = target[1:]
		}
		if len(target) == 0 {
			continue
		}
		target = slices.Clone(target)
		if m := packageVersion.FindStringSubmatch(target[0]); m != nil {
			target[0] = m[1]
		}
		if startsWithAny(target, allowed) {
			return true
		}
	}
	return false
}

// startsWithAny reports whether words begins with one of the allowed entries.
// An entry can be a program ("psql"), a program with arguments ("aws s3"), or a
// path. A bare name only matches a program found through PATH: ./psql could be
// anything.
func startsWithAny(words, allowed []string) bool {
	for _, entry := range allowed {
		if filepath.IsAbs(entry) && programName(words[0]) == programName(entry) {
			return true // a path can contain spaces
		}
		want := strings.Fields(entry)
		if len(want) == 0 || len(words) < len(want) {
			continue
		}
		if programName(words[0]) == programName(want[0]) && slices.Equal(words[1:len(want)], want[1:]) {
			return true
		}
	}
	return false
}

// programName normalizes a command name the way the OS looks it up.
func programName(s string) string {
	if runtime.GOOS != "windows" {
		return s
	}
	s = strings.ToLower(s)
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		s = strings.TrimSuffix(s, ext)
	}
	return s
}

func isNameByte(b byte, first bool) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || !first && b >= '0' && b <= '9'
}

// varRef reads a $NAME or ${NAME} reference at the start of s.
func varRef(s string) (name string, length int) {
	if len(s) < 2 || s[0] != '$' {
		return "", 0
	}
	start, braced := 1, s[1] == '{'
	if braced {
		start = 2
	}
	end := start
	for end < len(s) && isNameByte(s[end], end == start) {
		end++
	}
	if end == start || braced && (end >= len(s) || s[end] != '}') {
		return "", 0
	}
	if braced {
		return s[start:end], end + 1
	}
	return s[start:end], end
}

// expandArg finds references to the injected secrets in one argument. Any other
// text, including other variables, is passed through as it is.
func expandArg(arg string, secrets []string) Word {
	var w Word
	lit := 0
	for i := 0; i < len(arg); {
		if name, n := varRef(arg[i:]); n > 0 && slices.Contains(secrets, name) {
			w = append(w, segment{text: arg[lit:i]}, segment{text: name, ref: true})
			i += n
			lit = i
			continue
		}
		i++
	}
	return append(w, segment{text: arg[lit:]})
}

// splitLine splits a command line the way a POSIX shell would, for lines that
// are one simple command. Everything else is an error rather than a guess.
func splitLine(line string, secrets []string) ([]Word, error) {
	const useAlone = "a secret limited to certain commands runs without a shell, so "
	var (
		words  []Word
		cur    Word
		inWord bool
		quote  byte
	)
	put := func(s string) {
		inWord = true
		if n := len(cur); n > 0 && !cur[n-1].ref {
			cur[n-1].text += s
			return
		}
		cur = append(cur, segment{text: s})
	}
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			} else {
				put(string(ch))
			}
		case ch == '$':
			name, n := varRef(line[i:])
			if n == 0 || !slices.Contains(secrets, name) {
				return nil, fmt.Errorf(useAlone+"%q can only refer to the secrets passed to this command (use single quotes for a literal $)", line[i:min(i+20, len(line))])
			}
			inWord = true
			cur = append(cur, segment{text: name, ref: true})
			i += n - 1
		case ch == '`':
			return nil, fmt.Errorf(useAlone + "backticks are not available")
		case ch == '\\' && runtime.GOOS != "windows":
			i++
			if i >= len(line) {
				return nil, fmt.Errorf("the command ends with a backslash")
			}
			if quote == '"' && !strings.ContainsRune("\"\\$`", rune(line[i])) {
				put(`\`)
			}
			put(string(line[i]))
		case quote == '"':
			if ch == '"' {
				quote = 0
			} else {
				put(string(ch))
			}
		case ch == '\'' || ch == '"':
			quote = ch
			put("")
		case ch == ' ' || ch == '\t':
			if inWord {
				words, cur, inWord = append(words, cur), nil, false
			}
		case strings.IndexByte(";&|<>()\n\r*?[", ch) >= 0, !inWord && (ch == '~' || ch == '#'):
			return nil, fmt.Errorf(useAlone+"%q is not available (quote it if it is part of an argument)", string(ch))
		default:
			put(string(ch))
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("the command has an unclosed %c quote", quote)
	}
	if inWord {
		words = append(words, cur)
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("the command is empty")
	}
	return words, nil
}
