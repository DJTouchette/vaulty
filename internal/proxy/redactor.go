package proxy

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// Redactor replaces secret values in output with safe placeholders.
//
// It recognizes a value as it is, escaped for a URL or JSON, and encoded as
// base64 or hex, including base64 of a longer text that contains the value.
// Anything else, such as a reversed or split value, passes through.
type Redactor struct {
	replacer *strings.Replacer
}

type replacement struct{ find, label string }

// NewRedactor creates a redactor for one or more sets of secret name/value
// pairs. Sets are separate because two vaults can hold different values under
// the same name.
func NewRedactor(sets ...map[string]string) *Redactor {
	seen := map[string]bool{}
	var reps []replacement
	add := func(find, label string) {
		if find != "" && !seen[find] {
			seen[find] = true
			reps = append(reps, replacement{find, label})
		}
	}

	for _, secrets := range sets {
		names := make([]string, 0, len(secrets))
		for name := range secrets {
			names = append(names, name)
		}
		sort.Strings(names) // which label wins must not vary between runs
		for _, name := range names {
			addForms(secrets[name], name, add)
		}
	}

	// At any position the longest match wins, so a value is never half-replaced
	// by a shorter one it contains.
	sort.SliceStable(reps, func(i, j int) bool { return len(reps[i].find) > len(reps[j].find) })
	pairs := make([]string, 0, 2*len(reps))
	for _, r := range reps {
		pairs = append(pairs, r.find, r.label)
	}
	return &Redactor{replacer: strings.NewReplacer(pairs...)}
}

func addForms(value, name string, add func(find, label string)) {
	if value == "" {
		return
	}
	label := "[VAULTY:" + name + "]"
	add(value, label)
	if quoted, err := json.Marshal(value); err == nil {
		add(string(quoted[1:len(quoted)-1]), label)
	}

	// A command can print part of a multi-line value, such as a key file.
	if lines := strings.Split(value, "\n"); len(lines) > 1 {
		for _, line := range lines {
			if line = strings.TrimSpace(line); len(line) >= 16 && !strings.HasPrefix(line, "-----") {
				add(line, label)
			}
		}
	}

	add(url.QueryEscape(value), "[VAULTY:"+name+":url]")
	add(url.PathEscape(value), "[VAULTY:"+name+":url]")

	b64 := "[VAULTY:" + name + ":b64]"
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		add(enc.EncodeToString([]byte(value)), b64)
	}

	// Short values would match unrelated text in the forms below.
	if len(value) < 6 {
		return
	}
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for offset := range 3 {
			add(base64Core(enc, value, offset), b64)
		}
	}
	hexed := hex.EncodeToString([]byte(value))
	add(hexed, "[VAULTY:"+name+":hex]")
	add(strings.ToUpper(hexed), "[VAULTY:"+name+":hex]")
}

// base64Core returns the characters that appear wherever value sits offset
// bytes (mod 3) into a longer text that gets base64-encoded. The characters at
// each end that also depend on the neighboring bytes are left out.
func base64Core(enc *base64.Encoding, value string, offset int) string {
	s := enc.EncodeToString(append(make([]byte, offset), value...))
	if (offset+len(value))%3 != 0 {
		s = s[:len(s)-1]
	}
	return s[[]int{0, 2, 3}[offset]:]
}

// Redact replaces all known secret values in the input.
func (r *Redactor) Redact(input []byte) []byte {
	return []byte(r.replacer.Replace(string(input)))
}

// RedactString is a convenience wrapper for string input.
func (r *Redactor) RedactString(input string) string {
	return r.replacer.Replace(input)
}
