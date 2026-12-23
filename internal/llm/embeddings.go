package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	embeddingTimeout      = 60 * time.Second
	maxEmbeddingResponse  = 16 << 20
	maxEmbeddingBatchSize = 32
)

// EmbeddingClient calls an OpenAI-compatible /embeddings endpoint with bounded
// time and response size, and never follows redirects (which could leak the key).
type EmbeddingClient struct {
	cfg  EmbeddingConfig
	http *http.Client
}

// NewEmbeddingClient builds a client from decrypted settings.
func NewEmbeddingClient(cfg EmbeddingConfig) *EmbeddingClient {
	return &EmbeddingClient{cfg: cfg, http: &http.Client{
		Timeout: embeddingTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// ModelID is the configured model the returned vectors belong to.
func (c *EmbeddingClient) ModelID() string { return c.cfg.ModelID }

// EmbedQuery embeds one search query and returns its L2-normalized vector.
func (c *EmbeddingClient) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	vecs, err := c.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// Embed returns one L2-normalized vector per input, in input order. Every
// failure is a redacted *Error (or the context error) that never contains the
// API key or upstream response bodies.
func (c *EmbeddingClient) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if c.cfg.BaseURL == "" || c.cfg.ModelID == "" {
		return nil, newError(KindUpstream, "embedding base_url and model_id are not configured")
	}
	if len(inputs) == 0 || len(inputs) > maxEmbeddingBatchSize {
		return nil, fmt.Errorf("embed: %d inputs (want 1-%d)", len(inputs), maxEmbeddingBatchSize)
	}
	raw, err := c.post(ctx, inputs)
	if err != nil {
		return nil, err
	}
	return decodeEmbeddings(raw, len(inputs))
}

func (c *EmbeddingClient) post(ctx context.Context, inputs []string) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"model": c.cfg.ModelID, "input": inputs})
	if err != nil {
		return nil, fmt.Errorf("encode embedding request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, newError(KindUnreachable, "embedding base_url is not a valid request URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.cfg.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
			return nil, newError(KindUnreachable, "embedding server timed out after %s", embeddingTimeout)
		}
		return nil, newError(KindUnreachable, "embedding server is unreachable at the configured base_url")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxEmbeddingResponse+1))
	if err != nil {
		return nil, newError(KindUnreachable, "embedding server connection failed while reading the response")
	}
	if len(raw) > maxEmbeddingResponse {
		return nil, newError(KindUpstream, "embedding response exceeded %d bytes", maxEmbeddingResponse)
	}
	if err := classifyEmbeddingStatus(resp.StatusCode, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// decodeEmbeddings validates an OpenAI-style {"data":[{"index","embedding"}]}
// body: exactly one finite, non-zero vector per input with consistent dimensions.
func decodeEmbeddings(raw []byte, n int) ([][]float32, error) {
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, newError(KindBadResponse, "embedding server returned a malformed response")
	}
	if len(out.Data) != n {
		return nil, newError(KindBadResponse, "embedding server returned %d vectors for %d inputs", len(out.Data), n)
	}
	vecs := make([][]float32, n)
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= n || vecs[d.Index] != nil {
			return nil, newError(KindBadResponse, "embedding server returned an invalid vector index")
		}
		v, err := library.NormalizeEmbedding(d.Embedding)
		if err != nil {
			return nil, newError(KindBadResponse, "embedding server returned an invalid vector (%d dimensions)", len(d.Embedding))
		}
		vecs[d.Index] = v
	}
	for _, v := range vecs {
		if len(v) != len(vecs[0]) {
			return nil, newError(KindBadResponse, "embedding server returned vectors of inconsistent dimensions")
		}
	}
	return vecs, nil
}

// classifyEmbeddingStatus maps non-2xx responses to redacted errors.
func classifyEmbeddingStatus(status int, raw []byte) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return newError(KindAuthRejected, "embedding server rejected the API key (HTTP %d)", status)
	case status == http.StatusNotFound:
		return newError(KindUnknownModel, "embedding server does not know the configured model or endpoint (HTTP 404)")
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		if strings.Contains(strings.ToLower(string(raw)), "model") {
			return newError(KindUnknownModel, "embedding server rejected the configured model (HTTP %d)", status)
		}
		return newError(KindUpstream, "embedding server rejected the request (HTTP %d)", status)
	case status >= 300 && status < 400:
		return newError(KindUpstream, "embedding server redirected (HTTP %d); set base_url to the final API URL", status)
	default:
		return newError(KindUpstream, "embedding server request failed (HTTP %d)", status)
	}
}
