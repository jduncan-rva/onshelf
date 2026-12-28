package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	requestTimeout  = 90 * time.Second
	maxResponseSize = 1 << 20
)

// ErrorKind classifies a failed LLM call for distinct, actionable client errors.
type ErrorKind string

const (
	KindUnreachable  ErrorKind = "unreachable"
	KindAuthRejected ErrorKind = "auth_rejected"
	KindUnknownModel ErrorKind = "unknown_model"
	KindBadResponse  ErrorKind = "bad_response"
	KindUpstream     ErrorKind = "upstream_error"
)

// Error is a redacted LLM failure: Message never contains the API key or upstream bodies.
type Error struct {
	Kind    ErrorKind
	Message string
	// Status is the upstream HTTP status, or 0 when the failure was not an HTTP response.
	Status int
	// InputRejected marks a rejection of the request payload itself (HTTP 413 or an
	// input/context/token-length 400/422), so a smaller batch may still succeed.
	InputRejected bool
}

func (e *Error) Error() string { return e.Message }

func newError(kind ErrorKind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Response formats, in the order the client tries them.
const (
	FormatJSONSchema = "json_schema"
	FormatJSONObject = "json_object"
)

// Request is one structured-output chat completion.
type Request struct {
	System     string
	User       string
	SchemaName string
	Schema     map[string]any
}

// Result is the model's JSON object and the response format that produced it.
type Result struct {
	Content json.RawMessage
	Format  string
}

// Client calls an OpenAI-compatible /chat/completions endpoint with bounded
// time and response size, and never follows redirects (which could leak the key).
type Client struct {
	cfg  Config
	http *http.Client
}

// NewClient builds a client from decrypted settings.
func NewClient(cfg Config) *Client {
	return &Client{cfg: cfg, http: noRedirectClient(requestTimeout)}
}

// Complete requests strict json_schema output and falls back exactly once to
// json_object when the server rejects the schema request (HTTP 400/422) or
// returns content that is not a JSON object.
func (c *Client) Complete(ctx context.Context, req Request) (Result, error) {
	if c.cfg.BaseURL == "" || c.cfg.ModelID == "" {
		return Result{}, newError(KindUpstream, "llm base_url and model_id are not configured")
	}
	content, err := c.post(ctx, req, FormatJSONSchema)
	var llmErr *Error
	fallback := errors.As(err, &llmErr) && llmErr.Kind == KindBadResponse
	if err == nil {
		if obj, ok := jsonObject(content); ok {
			return Result{Content: obj, Format: FormatJSONSchema}, nil
		}
		fallback = true
	}
	if !fallback {
		return Result{}, err
	}
	content, err = c.post(ctx, req, FormatJSONObject)
	if err != nil {
		return Result{}, err
	}
	obj, ok := jsonObject(content)
	if !ok {
		return Result{}, newError(KindBadResponse, "llm response was not a JSON object")
	}
	return Result{Content: obj, Format: FormatJSONObject}, nil
}

// Test sends a tiny structured request and reports the response format that worked.
// Success requires the exact connection-test payload {"ok": true}, whichever format produced it.
func (c *Client) Test(ctx context.Context) (string, error) {
	res, err := c.Complete(ctx, Request{
		System:     "You are a connection test. Reply with a JSON object.",
		User:       `Return {"ok": true}.`,
		SchemaName: "connection_test",
		Schema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"ok": map[string]any{"type": "boolean"}},
			"required":             []string{"ok"},
			"additionalProperties": false,
		},
	})
	if err != nil {
		return "", err
	}
	if !isConnectionTestPayload(res.Content) {
		return "", newError(KindBadResponse, `llm response was not the connection test payload {"ok": true}`)
	}
	return res.Format, nil
}

// isConnectionTestPayload reports whether content is exactly an object whose only
// key is "ok" with boolean value true.
func isConnectionTestPayload(content json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil || len(fields) != 1 {
		return false
	}
	var ok bool
	return json.Unmarshal(fields["ok"], &ok) == nil && ok
}

func (c *Client) post(ctx context.Context, req Request, format string) (string, error) {
	body, err := json.Marshal(c.payload(req, format))
	if err != nil {
		return "", fmt.Errorf("encode llm request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", newError(KindUnreachable, "llm base_url is not a valid request URL")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if c.cfg.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.apiKey)
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// Transport errors include only the URL, never headers, but stay generic anyway.
		return "", newError(KindUnreachable, "llm server is unreachable at the configured base_url")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return "", newError(KindUnreachable, "llm server connection failed while reading the response")
	}
	if len(raw) > maxResponseSize {
		return "", newError(KindUpstream, "llm response exceeded %d bytes", maxResponseSize)
	}
	if err := classifyStatus(resp.StatusCode, raw, format); err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", newError(KindUpstream, "llm server returned a malformed chat completion")
	}
	return out.Choices[0].Message.Content, nil
}

func (c *Client) payload(req Request, format string) map[string]any {
	system := req.System
	rf := map[string]any{"type": format}
	if format == FormatJSONSchema {
		rf["json_schema"] = map[string]any{"name": req.SchemaName, "strict": true, "schema": req.Schema}
	} else {
		schema, _ := json.Marshal(req.Schema)
		system += "\n\nRespond with only a JSON object that matches this JSON Schema:\n" + string(schema)
	}
	p := map[string]any{
		"model": c.cfg.ModelID,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": req.User},
		},
		"temperature":     0,
		"response_format": rf,
	}
	if c.cfg.SuppressReasoning {
		p["reasoning_effort"] = "none"
	}
	return p
}

// classifyStatus maps non-2xx responses to redacted errors. On the json_schema
// attempt, 400/422 is reported as KindBadResponse so Complete falls back.
func classifyStatus(status int, raw []byte, format string) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return newError(KindAuthRejected, "llm server rejected the API key (HTTP %d)", status)
	case status == http.StatusNotFound:
		return newError(KindUnknownModel, "llm server does not know the configured model or endpoint (HTTP 404)")
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		if format == FormatJSONSchema {
			return newError(KindBadResponse, "llm server rejected the json_schema request (HTTP %d)", status)
		}
		if strings.Contains(strings.ToLower(string(raw)), "model") {
			return newError(KindUnknownModel, "llm server rejected the configured model (HTTP %d)", status)
		}
		return newError(KindUpstream, "llm server rejected the request (HTTP %d)", status)
	case status >= 300 && status < 400:
		return newError(KindUpstream, "llm server redirected (HTTP %d); set base_url to the final API URL", status)
	default:
		return newError(KindUpstream, "llm server request failed (HTTP %d)", status)
	}
}

// jsonObject strips an optional leading <think>…</think> block and code fence,
// returning the content only if it is a JSON object.
func jsonObject(content string) (json.RawMessage, bool) {
	s := strings.TrimSpace(content)
	if strings.HasPrefix(s, "<think>") {
		if i := strings.Index(s, "</think>"); i >= 0 {
			s = strings.TrimSpace(s[i+len("</think>"):])
		}
	}
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s, "```json"), "```"), "```"))
	if !strings.HasPrefix(s, "{") || !json.Valid([]byte(s)) {
		return nil, false
	}
	return json.RawMessage(s), true
}
