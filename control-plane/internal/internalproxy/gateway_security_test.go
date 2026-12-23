package internalproxy

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGatewayUntrustedUpstreamSecurity(t *testing.T) {
	const payload = `<html><script>alert(document.cookie)</script></html>`
	for _, tc := range []struct {
		name, contentType string
		status            int
		wantType          string
	}{
		{"html", "text/html; charset=utf-8", 200, "application/json"},
		{"fake SSE", "text/html; x=text/event-stream", 200, "application/json"},
		{"SSE", "text/event-stream; charset=utf-8", 200, "text/event-stream"},
		{"error", "text/html", 502, "application/json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupDB(t)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Api-Key") != "" || r.URL.Query().Get("key") != "" {
					t.Error("client credentials leaked upstream")
				}
				if got := r.Header.Get("Authorization"); got != "Bearer real-secret" {
					t.Errorf("provider auth = %q", got)
				}
				for key, value := range map[string]string{"Content-Type": tc.contentType, "Set-Cookie": "session=stolen", "Location": "https://evil.example/", "Refresh": "0;url=https://evil.example/", "Access-Control-Allow-Origin": "*", "Access-Control-Allow-Credentials": "true", "Content-Disposition": "inline", "X-Content-Type-Options": "off", "X-Request-Id": "request-123"} {
					w.Header().Set(key, value)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, payload)
			}))
			defer upstream.Close()
			p := mustProvider(t, "security", "openai-completions", upstream.URL)
			token := mustVirtualKey(t, 1, p.ID)
			mustProviderAPIKey(t, p.ID, "real-secret")
			rr := doRequest(t, "POST", "/v1/chat/completions?key="+token, map[string]string{"Authorization": "Bearer " + token, "X-Api-Key": token, "Cookie": "session=private", "Proxy-Authorization": "Basic secret"})
			if rr.Code != tc.status || rr.Body.String() != payload {
				t.Errorf("status/body = %d %q", rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Content-Type") != tc.wantType || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("unsafe response headers: %v", rr.Header())
			}
			for _, key := range []string{"Set-Cookie", "Location", "Refresh", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Content-Disposition"} {
				if rr.Header().Get(key) != "" {
					t.Errorf("forwarded %s", key)
				}
			}
			if rr.Header().Get("X-Request-Id") != "request-123" {
				t.Error("lost request id")
			}
		})
	}
}

func TestGatewaySSEFlushesBeforeUpstreamCompletes(t *testing.T) {
	setupDB(t)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer upstream.Close()
	p := mustProvider(t, "stream-security", "openai-completions", upstream.URL)
	token := mustVirtualKey(t, 1, p.ID)
	gateway := httptest.NewServer(http.HandlerFunc(handleProxy))
	defer gateway.Close()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	close(release)
	if err != nil || line != "data: first\n" {
		t.Fatalf("first event = %q, %v", line, err)
	}
	if resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("unsafe stream headers: %v", resp.Header)
	}
}

func TestGatewayAuthenticationErrorNoSniff(t *testing.T) {
	rr := doRequest(t, "POST", "/", nil)
	if rr.Code != http.StatusUnauthorized || rr.Header().Get("Content-Type") != "application/json" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("response: %d %v", rr.Code, rr.Header())
	}
}

type failingGatewayBody struct{}

func (failingGatewayBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failingGatewayBody) Close() error             { return nil }

func TestGatewayLocalErrorsNoSniff(t *testing.T) {
	for _, tc := range []struct {
		name, baseURL string
		badBody       bool
		status        int
	}{
		{"body read", "http://127.0.0.1:1", true, http.StatusBadRequest},
		{"upstream unavailable", "http://127.0.0.1:1", false, http.StatusBadGateway},
		{"invalid target", "://invalid", false, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupDB(t)
			p := mustProvider(t, "local-errors", "openai-completions", tc.baseURL)
			token := mustVirtualKey(t, 1, p.ID)
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+token)
			if tc.badBody {
				req.Body = failingGatewayBody{}
			}
			rr := httptest.NewRecorder()
			handleProxy(rr, req)
			if rr.Code != tc.status || rr.Header().Get("Content-Type") != "application/json" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("response: %d %v %q", rr.Code, rr.Header(), rr.Body.String())
			}
		})
	}
}

func TestGatewayRefusesCredentialedRedirects(t *testing.T) {
	for _, tc := range []struct{ api, header string }{{"anthropic-messages", "X-Api-Key"}, {"google-generative-ai", "X-Goog-Api-Key"}, {"openai-completions", "Authorization"}} {
		t.Run(tc.api, func(t *testing.T) {
			setupDB(t)
			reached := false
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
			defer destination.Close()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(tc.header) == "" {
					t.Errorf("missing provider credential %s", tc.header)
				}
				http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
			}))
			defer upstream.Close()
			p := mustProvider(t, "redirect", tc.api, upstream.URL)
			mustProviderAPIKey(t, p.ID, "real-secret")
			token := mustVirtualKey(t, 1, p.ID)
			rr := doRequest(t, "POST", "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + token})
			if reached || rr.Code != http.StatusBadGateway || rr.Header().Get("Location") != "" {
				t.Fatalf("redirect reached=%v status=%d headers=%v", reached, rr.Code, rr.Header())
			}
		})
	}
}

func TestGatewayEncodedResponses(t *testing.T) {
	for _, tc := range []struct {
		name, encoding, contentType, body string
		status, wantStatus                int
		wantType, wantBody                string
	}{
		{"gzip json", "gzip", "application/json", `{"ok":true}`, 200, 200, "application/json", `{"ok":true}`},
		{"gzip error", "gzip", "application/json", `{"error":"limited"}`, 429, 429, "application/json", `{"error":"limited"}`},
		{"gzip sse", "gzip", "text/event-stream", "data: hello\n\n", 200, 200, "text/event-stream", "data: hello\n\n"},
		{"unsupported", "br", "application/json", "compressed bytes", 200, 502, "application/json", ""},
		{"unsupported sse error", "br", "text/event-stream", "compressed bytes", 429, 502, "application/json", ""},
		{"stacked", "gzip, br", "application/json", "compressed bytes", 200, 502, "application/json", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupDB(t)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("Content-Encoding", tc.encoding)
				w.Header().Set("Anthropic-Ratelimit-Input-Tokens-Remaining", "123")
				w.Header().Set("Anthropic-Ratelimit-Output-Tokens-Reset", "2026-12-23T09:00:00Z")
				w.Header().Set("Anthropic-Unsafe", "not allowed")
				w.WriteHeader(tc.status)
				if tc.encoding == "gzip" {
					gz := gzip.NewWriter(w)
					_, _ = io.WriteString(gz, tc.body)
					_ = gz.Close()
				} else {
					_, _ = io.WriteString(w, tc.body)
				}
			}))
			defer upstream.Close()
			p := mustProvider(t, "encoding", "anthropic-messages", upstream.URL)
			token := mustVirtualKey(t, 1, p.ID)
			rr := doRequest(t, "POST", "/v1/messages", map[string]string{"Authorization": "Bearer " + token, "Accept-Encoding": "br"})
			if rr.Code != tc.wantStatus || rr.Header().Get("Content-Type") != tc.wantType || rr.Header().Get("Content-Encoding") != "" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("response %d %v %q", rr.Code, rr.Header(), rr.Body.String())
			}
			if tc.wantStatus == 502 {
				if strings.Contains(rr.Body.String(), tc.body) || !strings.Contains(rr.Body.String(), "unsupported upstream content encoding") {
					t.Fatalf("error body %q", rr.Body.String())
				}
				return
			}
			if rr.Body.String() != tc.wantBody {
				t.Errorf("body %q", rr.Body.String())
			}
			if rr.Header().Get("Anthropic-Ratelimit-Input-Tokens-Remaining") != "123" || rr.Header().Get("Anthropic-Ratelimit-Output-Tokens-Reset") == "" || rr.Header().Get("Anthropic-Unsafe") != "" {
				t.Errorf("metadata headers %v", rr.Header())
			}
		})
	}
}
