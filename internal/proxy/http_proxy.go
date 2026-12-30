package proxy

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ProxyResult holds the result of a proxied HTTP request.
type ProxyResult struct {
	StatusCode int
	Headers    map[string]string
	Body       string
}

// maxResponseBytes bounds what a response can make the daemon hold in memory.
const maxResponseBytes = 32 << 20

// DoRequest makes an authenticated HTTP request, injecting the secret and
// redacting the response. Errors are redacted too: they quote the URL, which
// holds the secret when it is injected as a query parameter.
//
// A redirect is followed only within the same origin. Any other is returned as
// it is, because the policy allowed the secret for the original host only and Go
// would forward a custom auth header to the new one.
func DoRequest(method, url string, headers map[string]string, body string, secret string, mode InjectMode, headerName string, redactor *Redactor) (*ProxyResult, error) {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}

	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	// Set user-provided headers
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Go decompresses a response only if it asked for compression itself. A
	// compressed body would pass the redactor unread.
	req.Header.Del("Accept-Encoding")

	// Inject the secret
	if err := InjectSecret(req, secret, mode, headerName); err != nil {
		return nil, fmt.Errorf("injecting secret: %w", err)
	}

	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			first := via[0].URL
			if len(via) >= 10 || next.URL.Scheme != first.Scheme || !strings.EqualFold(next.URL.Host, first.Host) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("executing request: %s", redactor.RedactString(err.Error()))
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading response: %s", redactor.RedactString(err.Error()))
	}
	if len(respBody) > maxResponseBytes {
		return nil, fmt.Errorf("response is larger than %d MiB", maxResponseBytes>>20)
	}

	// Redact any secret values from the response body
	redactedBody := string(redactor.Redact(respBody))

	// Collect response headers
	respHeaders := make(map[string]string)
	for k := range resp.Header {
		respHeaders[k] = redactor.RedactString(resp.Header.Get(k))
	}

	return &ProxyResult{
		StatusCode: resp.StatusCode,
		Headers:    respHeaders,
		Body:       redactedBody,
	}, nil
}
