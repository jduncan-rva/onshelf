package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	embeddingTimeout      = 60 * time.Second
	maxEmbeddingResponse  = int64(16 << 20)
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
	return &EmbeddingClient{cfg: cfg, http: noRedirectClient(embeddingTimeout)}
}

// SpaceID is the internal embedding vector space identifier for this client's
// normalized base URL and model ID.
func (c *EmbeddingClient) SpaceID() string {
	return EmbeddingSpaceID(c.cfg.BaseURL, c.cfg.ModelID)
}

// EmbeddingSpaceID returns an opaque internal identifier for the embedding
// vector space defined by baseURL and modelID (excluding credentials).
// Normalization matches settings save (trimming whitespace and literal trailing
// slashes) without rewriting escaped paths or authority.
func EmbeddingSpaceID(baseURL, modelID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	model := strings.TrimSpace(modelID)
	if base == "" || model == "" {
		return ""
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%s\n%d:%s", len(base), base, len(model), model)
	return "space:v1:" + hex.EncodeToString(h.Sum(nil))
}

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
	return postProviderJSON(ctx, c.http, c.cfg, providerCall{
		noun: "embedding", path: "/embeddings", timeout: embeddingTimeout, maxBytes: maxEmbeddingResponse,
	}, map[string]any{"model": c.cfg.ModelID, "input": inputs})
}

// providerCall describes one bounded JSON POST to a provider endpoint.
type providerCall struct {
	noun     string
	path     string
	timeout  time.Duration
	maxBytes int64
}

// postProviderJSON posts payload to <base_url><path> and returns the 2xx body.
// Every failure is a redacted *Error (or the context error) that never contains
// the API key or upstream response bodies.
func postProviderJSON(ctx context.Context, hc *http.Client, cfg ProviderConfig, call providerCall, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", call.noun, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL+call.path, bytes.NewReader(body))
	if err != nil {
		return nil, newError(KindUnreachable, "%s base_url is not a valid request URL", call.noun)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if cfg.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.apiKey)
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
			return nil, newError(KindUnreachable, "%s server timed out after %s", call.noun, call.timeout)
		}
		return nil, newError(KindUnreachable, "%s server is unreachable at the configured base_url", call.noun)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, call.maxBytes+1))
	if err != nil {
		return nil, newError(KindUnreachable, "%s server connection failed while reading the response", call.noun)
	}
	if int64(len(raw)) > call.maxBytes {
		return nil, newError(KindUpstream, "%s response exceeded %d bytes", call.noun, call.maxBytes)
	}
	if err := classifyProviderStatus(call.noun, resp.StatusCode, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

var errBlockedLinkLocal = errors.New("blocked link-local address")

func isBlockedProviderAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	return addr.Unmap().IsLinkLocalUnicast()
}

func checkProviderDialAddr(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("invalid dial address: %w", err)
	}
	if isBlockedProviderAddr(ap.Addr()) {
		return errBlockedLinkLocal
	}
	return nil
}

// providerTransport shares guarded keep-alive connections across provider clients.
var providerTransport = func() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   checkProviderDialAddr,
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialer.DialContext
	return transport
}()

// noRedirectClient never follows redirects (which could leak the key), ignores
// proxy env vars, and refuses link-local addresses at dial time.
func noRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: providerTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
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

// inputRejectionHints are lowercase phrases of a 400/422 body that complains
// about the input length rather than the model (checked before "model", since
// "maximum context length of this model" mentions both). They are phrases, not
// bare words, so an echoed model ID such as "context-embed" never matches.
var inputRejectionHints = []string{"context length", "context window", "maximum context", "too long", "too large", "token limit", "token length", "maximum number of tokens"}

func isInputRejection(status int, raw []byte) bool {
	if status == http.StatusRequestEntityTooLarge {
		return true
	}
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	body := strings.ToLower(string(raw))
	for _, h := range inputRejectionHints {
		if strings.Contains(body, h) {
			return true
		}
	}
	return false
}

// classifyProviderStatus maps non-2xx responses to redacted errors.
func classifyProviderStatus(noun string, status int, raw []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	err := classifyProviderKind(noun, status, raw)
	err.Status = status
	err.InputRejected = isInputRejection(status, raw)
	return err
}

func classifyProviderKind(noun string, status int, raw []byte) *Error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return newError(KindAuthRejected, "%s server rejected the API key (HTTP %d)", noun, status)
	case status == http.StatusNotFound:
		return newError(KindUnknownModel, "%s server does not know the configured model or endpoint (HTTP 404)", noun)
	case status == http.StatusRequestEntityTooLarge:
		return newError(KindUpstream, "%s server rejected the input as too large (HTTP 413)", noun)
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		if isInputRejection(status, raw) {
			return newError(KindUpstream, "%s server rejected the input size (HTTP %d)", noun, status)
		}
		if strings.Contains(strings.ToLower(string(raw)), "model") {
			return newError(KindUnknownModel, "%s server rejected the configured model (HTTP %d)", noun, status)
		}
		return newError(KindUpstream, "%s server rejected the request (HTTP %d)", noun, status)
	case status >= 300 && status < 400:
		return newError(KindUpstream, "%s server redirected (HTTP %d); set base_url to the final API URL", noun, status)
	default:
		return newError(KindUpstream, "%s server request failed (HTTP %d)", noun, status)
	}
}
