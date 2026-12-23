package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"
)

const (
	rerankTimeout     = 30 * time.Second
	maxRerankResponse = int64(4 << 20)
)

// RerankClient calls a Jina/llama-server style /rerank endpoint with bounded
// time and response size, and never follows redirects (which could leak the key).
type RerankClient struct {
	cfg  RerankerConfig
	http *http.Client
}

// NewRerankClient builds a client from decrypted settings.
func NewRerankClient(cfg RerankerConfig) *RerankClient {
	return &RerankClient{cfg: cfg, http: noRedirectClient(rerankTimeout)}
}

// ModelID is the configured reranker model.
func (c *RerankClient) ModelID() string { return c.cfg.ModelID }

// Rerank scores every document against the query and returns one relevance
// score per document, in document order. Every failure is a redacted *Error
// (or the context error) that never contains the API key or upstream bodies.
func (c *RerankClient) Rerank(ctx context.Context, query string, documents []string) ([]float64, error) {
	if c.cfg.BaseURL == "" || c.cfg.ModelID == "" {
		return nil, newError(KindUpstream, "reranker base_url and model_id are not configured")
	}
	if len(documents) == 0 {
		return nil, fmt.Errorf("rerank: no documents")
	}
	raw, err := postProviderJSON(ctx, c.http, c.cfg, providerCall{
		noun: "reranker", path: "/rerank", timeout: rerankTimeout, maxBytes: maxRerankResponse,
	}, map[string]any{"model": c.cfg.ModelID, "query": query, "documents": documents, "top_n": len(documents)})
	if err != nil {
		return nil, err
	}
	return decodeRerank(raw, len(documents))
}

// decodeRerank validates {"results":[{"index","relevance_score"}]}: exactly one
// finite score per document with every index in range and unique.
func decodeRerank(raw []byte, n int) ([]float64, error) {
	var out struct {
		Results []struct {
			Index *int     `json:"index"`
			Score *float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, newError(KindBadResponse, "reranker server returned a malformed response")
	}
	if len(out.Results) != n {
		return nil, newError(KindBadResponse, "reranker server returned %d results for %d documents", len(out.Results), n)
	}
	scores := make([]float64, n)
	seen := make([]bool, n)
	for _, r := range out.Results {
		if r.Index == nil || r.Score == nil || *r.Index < 0 || *r.Index >= n || seen[*r.Index] {
			return nil, newError(KindBadResponse, "reranker server returned an invalid result index")
		}
		if math.IsNaN(*r.Score) || math.IsInf(*r.Score, 0) {
			return nil, newError(KindBadResponse, "reranker server returned a non-finite score")
		}
		seen[*r.Index] = true
		scores[*r.Index] = *r.Score
	}
	return scores, nil
}
