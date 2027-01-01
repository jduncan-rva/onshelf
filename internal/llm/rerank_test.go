package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRerankClient(t *testing.T) {
	t.Parallel()
	const secret = "sk-rerank-never-leaked"
	var reply string
	var status int
	var got struct {
		Model     string   `json:"model"`
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
		TopN      int      `json:"top_n"`
	}
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		if status != 0 {
			http.Error(w, "upstream body "+secret, status)
			return
		}
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	c := NewRerankClient(RerankerConfig{BaseURL: srv.URL + "/v1", ModelID: "qwen3-reranker", apiKey: secret})

	reply = `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":-2.5}]}`
	scores, err := c.Rerank(context.Background(), "q", []string{"a", "b"})
	if err != nil || scores[0] != -2.5 || scores[1] != 0.9 {
		t.Fatalf("scores = %v, %v", scores, err)
	}
	if gotAuth != "Bearer "+secret || got.Model != "qwen3-reranker" || got.Query != "q" || got.TopN != 2 || len(got.Documents) != 2 {
		t.Fatalf("request = %+v auth=%q", got, gotAuth)
	}

	for name, body := range map[string]string{
		"malformed":    `nope`,
		"short":        `{"results":[{"index":0,"relevance_score":1}]}`,
		"out of range": `{"results":[{"index":0,"relevance_score":1},{"index":2,"relevance_score":1}]}`,
		"negative":     `{"results":[{"index":0,"relevance_score":1},{"index":-1,"relevance_score":1}]}`,
		"duplicate":    `{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":1}]}`,
		"missing":      `{"results":[{"index":0,"relevance_score":1},{"index":1}]}`,
		"null score":   `{"results":[{"index":0,"relevance_score":null},{"index":1,"relevance_score":1}]}`,
		"overflow":     `{"results":[{"index":0,"relevance_score":1e999},{"index":1,"relevance_score":1}]}`,
	} {
		reply = body
		_, err := c.Rerank(context.Background(), "q", []string{"a", "b"})
		var le *Error
		if !errors.As(err, &le) || le.Kind != KindBadResponse {
			t.Fatalf("%s: err = %v", name, err)
		}
	}

	for st, kind := range map[int]ErrorKind{401: KindAuthRejected, 404: KindUnknownModel, 500: KindUpstream, 302: KindUpstream} {
		status = st
		_, err := c.Rerank(context.Background(), "q", []string{"a", "b"})
		var le *Error
		if !errors.As(err, &le) || le.Kind != kind || strings.Contains(err.Error(), secret) {
			t.Fatalf("status %d: err = %v", st, err)
		}
	}
	status = 0

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Rerank(ctx, "q", []string{"a", "b"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if _, err := NewRerankClient(RerankerConfig{}).Rerank(context.Background(), "q", []string{"a"}); err == nil {
		t.Fatal("unconfigured must fail")
	}
}

func TestRerankClientOversizedResponse(t *testing.T) {
	t.Parallel()
	const secret = "sk-rerank-oversize-secret"
	const sentinel = "UPSTREAM-BODY-SENTINEL"
	body := `{"debug":"` + sentinel + `","results":[{"index":0,"relevance_score":1},{"index":1,"relevance_score":0.5}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeOversized(w, body, maxRerankResponse)
	}))
	t.Cleanup(srv.Close)

	scores, err := NewRerankClient(RerankerConfig{BaseURL: srv.URL, ModelID: "m", apiKey: secret}).Rerank(context.Background(), "q", []string{"a", "b"})
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Kind != KindUpstream {
		t.Fatalf("err = %v, want KindUpstream *Error", err)
	}
	if scores != nil {
		t.Fatalf("oversized reply returned scores: %v", scores)
	}
	for _, leak := range []string{secret, sentinel} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %v", leak, err)
		}
	}
}
