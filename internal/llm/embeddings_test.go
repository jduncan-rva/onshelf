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
