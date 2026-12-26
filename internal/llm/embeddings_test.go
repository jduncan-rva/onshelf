package llm

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddingSpaceID(t *testing.T) {
	t.Parallel()
	base := EmbeddingSpaceID("https://api.example.test/v1", "text-embed")
	if base == "" || base == "text-embed" || strings.Contains(base, "example.test") {
		t.Fatalf("unexpected space ID: %q", base)
	}
	same := []struct{ url, model string }{
		{"https://api.example.test/v1/", "text-embed"},
		{"HTTPS://API.EXAMPLE.TEST:443/v1", " text-embed "},
		{" https://api.example.test:443/v1/// ", "text-embed"},
	}
	for _, tc := range same {
		if got := EmbeddingSpaceID(tc.url, tc.model); got != base {
			t.Errorf("EmbeddingSpaceID(%q, %q) = %q, want %q", tc.url, tc.model, got, base)
		}
	}
	diff := []struct{ url, model string }{
		{"http://api.example.test/v1", "text-embed"},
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
	if got := EmbeddingSpaceID("http://[::1]:80/v1/", "m"); got != EmbeddingSpaceID("http://[::1]/v1", "m") {
		t.Errorf("IPv6 default port mismatch: %q", got)
	}
	if got := EmbeddingSpaceID("", "m"); got != "" {
		t.Errorf("empty URL = %q, want empty", got)
	}
	if got := EmbeddingSpaceID("https://api.example.test/v1", " "); got != "" {
		t.Errorf("empty model = %q, want empty", got)
	}
	if got := EmbeddingSpaceID("://bad", "m"); got == "" {
		t.Errorf("malformed URL should not panic or return empty")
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
