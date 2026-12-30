package proxy

import (
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRedactEncodedForms(t *testing.T) {
	const secret = `sk/live+"9f3kd82"`
	r := NewRedactor(map[string]string{"K": secret})
	for prefix := range 4 {
		text := strings.Repeat("u", prefix) + secret + ":pw"
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawURLEncoding} {
			if got := r.RedactString(enc.EncodeToString([]byte(text))); !strings.Contains(got, "[VAULTY:K:b64]") {
				t.Errorf("offset %d: base64 of a longer text passed through: %s", prefix, got)
			}
		}
	}
	if got := r.RedactString(hex.EncodeToString([]byte(secret))); got != "[VAULTY:K:hex]" {
		t.Errorf("hex: %s", got)
	}
	odd := NewRedactor(map[string]string{"K": "a/b\"&é"})
	for _, form := range []string{`a\/b\"&é`, `a/b\"\u0026é`, `a/b\"&\u00e9`, `a\/b\"&\u00e9`} {
		if got := odd.RedactString(form); got != "[VAULTY:K]" {
			t.Errorf("%s: %s", form, got)
		}
	}
	if got := r.RedactString(`{"key":"sk/live+\"9f3kd82\""}`); got != `{"key":"[VAULTY:K]"}` {
		t.Errorf("json: %s", got)
	}
}

func TestRedactPartOfMultilineSecret(t *testing.T) {
	r := NewRedactor(map[string]string{"PEM": "-----BEGIN KEY-----\nMIIEvQIBADANBgkqhkiG9w0B\nAQEFAASCBKcwggSjAgEAAoIB\n-----END KEY-----\n"})
	if got := r.RedactString("line: AQEFAASCBKcwggSjAgEAAoIB"); got != "line: [VAULTY:PEM]" {
		t.Errorf("got %q", got)
	}
}

func TestRedactOverlappingValues(t *testing.T) {
	r := NewRedactor(map[string]string{"SHORT": "abc", "LONG": "abcdef"})
	if got := r.RedactString("abcdef abc"); got != "[VAULTY:LONG] [VAULTY:SHORT]" {
		t.Errorf("got %q", got)
	}
}

func TestErrorDoesNotLeakQuerySecret(t *testing.T) {
	const secret = "query-secret-value"
	_, err := DoRequest("GET", "http://127.0.0.1:1/x", nil, "", secret, InjectQuery, "", NewRedactor(map[string]string{"K": secret}))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("err = %v", err)
	}
}

func TestRedirectDoesNotCarrySecretElsewhere(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/within":
			http.Redirect(w, r, "/done", http.StatusFound)
		}
	}))
	defer first.Close()

	do := func(path string) int {
		t.Helper()
		resp, err := DoRequest("GET", first.URL+path, nil, "", "s3cret-value", InjectHeader, "X-Api-Key", NewRedactor())
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	if code := do("/away"); code != http.StatusFound || reached {
		t.Errorf("status %d, other host reached: %v", code, reached)
	}
	if code := do("/within"); code != http.StatusOK {
		t.Errorf("a redirect within the same origin should be followed, got %d", code)
	}
}

// A compressed body would pass the redactor unread.
func TestCompressionIsNotLeftToTheCaller(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.Header.Get("Accept-Encoding")))
	}))
	defer srv.Close()
	resp, err := DoRequest("GET", srv.URL, map[string]string{"accept-encoding": "br"}, "", "x", InjectBearer, "", NewRedactor())
	if err != nil || resp.Body == "br" {
		t.Errorf("body = %+v, err = %v", resp, err)
	}
}
