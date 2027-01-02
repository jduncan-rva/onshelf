package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEmbeddingSpaceID(t *testing.T) {
	t.Parallel()
	base := EmbeddingSpaceID("https://api.example.test/v1", "text-embed")
	if base == "" || base == "text-embed" || strings.Contains(base, "example.test") {
		t.Fatalf("unexpected space ID: %q", base)
	}
	same := []struct{ url, model string }{
		{"https://api.example.test/v1/", "text-embed"},
		{" https://api.example.test/v1/// ", " text-embed "},
	}
	for _, tc := range same {
		if got := EmbeddingSpaceID(tc.url, tc.model); got != base {
			t.Errorf("EmbeddingSpaceID(%q, %q) = %q, want %q", tc.url, tc.model, got, base)
		}
	}
	diff := []struct{ url, model string }{
		{"https://api.example.test/v1%2F", "text-embed"},
		{"http://api.example.test/v1", "text-embed"},
		{"HTTPS://API.EXAMPLE.TEST:443/v1", "text-embed"},
		{"https://api.example.test:443/v1", "text-embed"},
		{"https://api.example.test:8443/v1", "text-embed"},
		{"https://api.example.test/v2", "text-embed"},
		{"https://api.example.test/V1", "text-embed"},
		{"https://other.example.test/v1", "text-embed"},
		{"https://api.example.test/v1", "text-embed-2"},
		{"https://api.example.test/v1", "Text-Embed"},
	}
	for _, tc := range diff {
		if got := EmbeddingSpaceID(tc.url, tc.model); got == base || got == "" {
			t.Errorf("EmbeddingSpaceID(%q, %q) = %q, want distinct non-empty ID from %q", tc.url, tc.model, got, base)
		}
	}
	if got := EmbeddingSpaceID("", "m"); got != "" {
		t.Errorf("empty URL = %q, want empty", got)
	}
	if got := EmbeddingSpaceID("https://api.example.test/v1", " "); got != "" {
		t.Errorf("empty model = %q, want empty", got)
	}
	c := NewEmbeddingClient(EmbeddingConfig{BaseURL: "https://api.example.test/v1", ModelID: "text-embed", apiKey: "sk-ignored"})
	if c.SpaceID() != base {
		t.Errorf("Client.SpaceID() = %q, want %q", c.SpaceID(), base)
	}
}

func embeddingResponse(vecs map[int][]float32) []byte {
	data := make([]map[string]any, 0, len(vecs))
	for i, v := range vecs {
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": v})
	}
	b, _ := json.Marshal(map[string]any{"object": "list", "data": data})
	return b
}

func TestEmbeddingClientEmbed(t *testing.T) {
	t.Parallel()
	const secret = "sk-embed-client-secret"
	var gotAuth string
	var got struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		// Out-of-order indices are reassembled in input order.
		_, _ = w.Write(embeddingResponse(map[int][]float32{1: {0, 2}, 0: {3, 4}}))
	}))
	t.Cleanup(srv.Close)

	c := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL + "/v1", ModelID: "m", apiKey: secret})
	vecs, err := c.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+secret || got.Model != "m" || len(got.Input) != 2 || got.Input[1] != "b" {
		t.Fatalf("request = %q %+v", gotAuth, got)
	}
	near := func(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-6 }
	if !near(vecs[0][0], 0.6) || !near(vecs[0][1], 0.8) || !near(vecs[1][1], 1) {
		t.Fatalf("vectors not normalized in input order: %v", vecs)
	}
}

func TestEmbeddingClientRedactedFailures(t *testing.T) {
	t.Parallel()
	const secret = "sk-embed-redact-me"
	cases := []struct {
		name string
		h    http.HandlerFunc
		kind ErrorKind
	}{
		{"auth", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad key "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		}, KindAuthRejected},
		{"unknown model", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":"model not found `+secret+`"}`, http.StatusBadRequest)
		}, KindUnknownModel},
		{"redirect not followed", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://evil.example.test/steal", http.StatusTemporaryRedirect)
		}, KindUpstream},
		{"count mismatch", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(embeddingResponse(map[int][]float32{0: {1}}))
		}, KindBadResponse},
		{"zero vector", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(embeddingResponse(map[int][]float32{0: {0, 0}, 1: {1, 0}}))
		}, KindBadResponse},
		{"inconsistent dims", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(embeddingResponse(map[int][]float32{0: {1, 0}, 1: {1, 0, 0}}))
		}, KindBadResponse},
		{"malformed", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<html>" + secret))
		}, KindBadResponse},
		{"negative index", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"debug":"`+secret+`","data":[{"index":-1,"embedding":[1,0]},{"index":0,"embedding":[0,1]}]}`)
		}, KindBadResponse},
		{"out-of-range index", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"debug":"`+secret+`","data":[{"index":0,"embedding":[1,0]},{"index":2,"embedding":[0,1]}]}`)
		}, KindBadResponse},
		{"duplicate index", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"debug":"`+secret+`","data":[{"index":0,"embedding":[1,0]},{"index":0,"embedding":[0,1]}]}`)
		}, KindBadResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(tc.h)
			t.Cleanup(srv.Close)
			_, err := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL, ModelID: "m", apiKey: secret}).Embed(context.Background(), []string{"a", "b"})
			e, ok := errors.AsType[*Error](err)
			if !ok || e.Kind != tc.kind {
				t.Fatalf("err = %v, want kind %s", err, tc.kind)
			}
			if strings.Contains(e.Message, secret) {
				t.Fatalf("error leaked secret: %s", e.Message)
			}
		})
	}
}

func TestEmbeddingClientInputRejectionClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		status   int
		body     string
		kind     ErrorKind
		rejected bool
	}{
		{"413", http.StatusRequestEntityTooLarge, "payload too big", KindUpstream, true},
		{"context length mentions model", http.StatusBadRequest, `{"error":"This model's maximum context length is 8192 tokens"}`, KindUpstream, true},
		{"422 token limit", http.StatusUnprocessableEntity, "input exceeds token limit", KindUpstream, true},
		{"model id echoing context", http.StatusBadRequest, `{"error":"model 'context-embed' not found"}`, KindUnknownModel, false},
		{"model id echoing token", http.StatusUnprocessableEntity, `{"error":"model 'token-embed' does not exist"}`, KindUnknownModel, false},
		{"model id echoing tokens", http.StatusBadRequest, `{"error":"model 'tokens-embed' not found"}`, KindUnknownModel, false},
		{"quota mentioning tokens", http.StatusBadRequest, `{"error":"monthly quota of tokens used"}`, KindUpstream, false},
		{"quota exceeded", http.StatusBadRequest, `{"error":"quota exceeded"}`, KindUpstream, false},
		{"unknown model 400", http.StatusBadRequest, `{"error":"model 'x' not found"}`, KindUnknownModel, false},
		{"404", http.StatusNotFound, "nope", KindUnknownModel, false},
		{"429", http.StatusTooManyRequests, "too many tokens per minute", KindUpstream, false},
		{"500", http.StatusInternalServerError, "context deadline", KindUpstream, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err, _ := classifyProviderStatus("embedding", tc.status, []byte(tc.body)).(*Error)
			if err == nil || err.Kind != tc.kind || err.InputRejected != tc.rejected {
				t.Fatalf("got %+v, want kind %s rejected %v", err, tc.kind, tc.rejected)
			}
		})
	}
}

// writeOversized sends body (a complete, valid JSON document) followed by
// trailing JSON whitespace until the reply exceeds limit bytes. Only the byte
// cap can reject it: the document decodes cleanly, and any sentinel inside body
// lies within the bytes the client reads.
func writeOversized(w http.ResponseWriter, body string, limit int64) {
	_, _ = io.WriteString(w, body)
	chunk := bytes.Repeat([]byte(" "), 64<<10)
	for written := int64(len(body)); written <= limit; written += int64(len(chunk)) {
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
}

func TestEmbeddingClientOversizedResponse(t *testing.T) {
	t.Parallel()
	const secret = "sk-embed-oversize-secret"
	const sentinel = "UPSTREAM-BODY-SENTINEL"
	body := `{"object":"list","debug":"` + sentinel + `","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[0,1]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeOversized(w, body, maxEmbeddingResponse)
	}))
	t.Cleanup(srv.Close)

	vecs, err := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL, ModelID: "m", apiKey: secret}).Embed(context.Background(), []string{"a", "b"})
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Kind != KindUpstream {
		t.Fatalf("err = %v, want KindUpstream *Error", err)
	}
	if vecs != nil {
		t.Fatalf("oversized reply returned vectors: %v", vecs)
	}
	for _, leak := range []string{secret, sentinel} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %v", leak, err)
		}
	}
}

func TestPostProviderJSONClientTimeout(t *testing.T) {
	t.Parallel()
	const secret = "sk-embed-timeout-secret"
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	const timeout = 25 * time.Millisecond
	ctx := context.Background()
	cfg := ProviderConfig{BaseURL: srv.URL, ModelID: "m", apiKey: secret}
	call := providerCall{noun: "embedding", path: "/embeddings", timeout: timeout, maxBytes: maxEmbeddingResponse}

	raw, err := postProviderJSON(ctx, noRedirectClient(timeout), cfg, call, map[string]any{"model": "m", "input": []string{"a"}})
	if ctx.Err() != nil {
		t.Fatalf("caller context unexpectedly canceled: %v", ctx.Err())
	}
	if raw != nil {
		t.Fatalf("timeout returned body: %q", raw)
	}
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Kind != KindUnreachable {
		t.Fatalf("err = %v, want KindUnreachable *Error", err)
	}
	if !strings.Contains(e.Message, "timed out") {
		t.Fatalf("err message = %q, want timeout classification", e.Message)
	}
	for _, leak := range []string{secret, srv.URL, "Client.Timeout", "context deadline"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %v", leak, err)
		}
	}
}

func TestPostProviderJSONBodyInterrupted(t *testing.T) {
	t.Parallel()
	const secret = "sk-embed-drop-secret"
	const sentinel = "PARTIAL-BODY-SENTINEL"
	partial := `{"debug":"` + sentinel + `","secret":"` + secret + `","data":[`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer does not support hijacking")
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack connection: %v", err)
			return
		}
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(partial)+1024, partial)
		_ = buf.Flush()
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)

	cfg := ProviderConfig{BaseURL: srv.URL, ModelID: "m", apiKey: secret}
	call := providerCall{noun: "embedding", path: "/embeddings", timeout: 5 * time.Second, maxBytes: maxEmbeddingResponse}

	raw, err := postProviderJSON(context.Background(), noRedirectClient(5*time.Second), cfg, call, map[string]any{"model": "m", "input": []string{"a"}})
	if raw != nil {
		t.Fatalf("interrupted body returned bytes: %q", raw)
	}
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Kind != KindUnreachable {
		t.Fatalf("err = %v, want KindUnreachable *Error", err)
	}
	for _, leak := range []string{secret, sentinel, srv.URL, "unexpected EOF", partial} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %v", leak, err)
		}
	}
}
