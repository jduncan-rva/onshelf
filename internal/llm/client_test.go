package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type recorded struct {
	auth string
	body map[string]any
}

func mockLLM(t *testing.T, handler func(n int, req map[string]any, w http.ResponseWriter)) (*httptest.Server, *[]recorded) {
	t.Helper()
	var mu sync.Mutex
	var calls []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		mu.Lock()
		calls = append(calls, recorded{auth: r.Header.Get("Authorization"), body: body})
		n := len(calls)
		mu.Unlock()
		handler(n, body, w)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func reply(w http.ResponseWriter, content string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}}},
	})
}

func formatOf(r recorded) string {
	rf, _ := r.body["response_format"].(map[string]any)
	f, _ := rf["type"].(string)
	return f
}

func TestCompleteStrictSchemaAndReasoning(t *testing.T) {
	t.Parallel()
	srv, calls := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		reply(w, "<think>hmm</think>\n{\"ok\":true}")
	})
	c := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m1", SuppressReasoning: true, apiKey: "sk-secret"})
	format, err := c.Test(context.Background())
	if err != nil || format != FormatJSONSchema {
		t.Fatalf("test = %q, %v", format, err)
	}
	got := (*calls)[0]
	rf := got.body["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if got.auth != "Bearer sk-secret" || rf["type"] != FormatJSONSchema || js["strict"] != true || got.body["model"] != "m1" || got.body["reasoning_effort"] != "none" {
		t.Fatalf("unexpected request: auth=%q body=%v", got.auth, got.body)
	}

	// suppress_reasoning off and no key: neither field is sent.
	c = NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m1"})
	if _, err := c.Test(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := (*calls)[1]; got.auth != "" || got.body["reasoning_effort"] != nil {
		t.Fatalf("unexpected auth/reasoning: %+v", got)
	}
}

func TestCompleteFallsBackExactlyOnce(t *testing.T) {
	t.Parallel()
	cases := map[string]func(w http.ResponseWriter){
		"schema rejected": func(w http.ResponseWriter) {
			http.Error(w, `{"error":"response_format json_schema unsupported"}`, http.StatusBadRequest)
		},
		"non-JSON content": func(w http.ResponseWriter) { reply(w, "Sure! ok is true.") },
	}
	for name, first := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, calls := mockLLM(t, func(n int, _ map[string]any, w http.ResponseWriter) {
				if n == 1 {
					first(w)
					return
				}
				reply(w, "```json\n{\"ok\":true}\n```")
			})
			res, err := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m"}).Complete(context.Background(), Request{System: "s", User: "u", SchemaName: "x", Schema: map[string]any{"type": "object"}})
			if err != nil || res.Format != FormatJSONObject || string(res.Content) != `{"ok":true}` {
				t.Fatalf("result = %+v, %v", res, err)
			}
			if len(*calls) != 2 || formatOf((*calls)[0]) != FormatJSONSchema || formatOf((*calls)[1]) != FormatJSONObject {
				t.Fatalf("calls = %+v", *calls)
			}
			sys := (*calls)[1].body["messages"].([]any)[0].(map[string]any)["content"].(string)
			if !strings.Contains(sys, `{"type":"object"}`) {
				t.Fatalf("fallback prompt lacks schema: %q", sys)
			}
		})
	}

	// Fallback that also fails is reported, with no third attempt.
	srv, calls := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) { reply(w, "not json") })
	_, err := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m"}).Test(context.Background())
	var llmErr *Error
	if !errors.As(err, &llmErr) || llmErr.Kind != KindBadResponse || len(*calls) != 2 {
		t.Fatalf("err = %v, calls = %d", err, len(*calls))
	}
}

func TestTestReportsDistinctRedactedErrors(t *testing.T) {
	t.Parallel()
	const secret = "sk-very-secret"
	status := func(code int, body string) string {
		srv, _ := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
			http.Error(w, body, code)
		})
		return srv.URL + "/v1"
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" && r.URL.Path != "/v1/chat/completions" {
			t.Errorf("redirect target received the API key")
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)

	cases := []struct {
		name        string
		baseURL     string
		want        ErrorKind
		unreachable bool
	}{
		{"unreachable", "http://llm.invalid/v1", KindUnreachable, true},
		{"auth", status(http.StatusUnauthorized, `{"error":"Incorrect API key `+secret+`"}`), KindAuthRejected, false},
		{"forbidden", status(http.StatusForbidden, "nope"), KindAuthRejected, false},
		{"unknown model 404", status(http.StatusNotFound, `{"error":"model not found"}`), KindUnknownModel, false},
		{"unknown model 400", status(http.StatusBadRequest, `{"error":"invalid model ID"}`), KindUnknownModel, false},
		{"wrong path", strings.TrimSuffix(status(http.StatusTeapot, ""), "/v1"), KindUnknownModel, false},
		{"server error", status(http.StatusInternalServerError, secret), KindUpstream, false},
		{"redirect", redirect.URL + "/v1", KindUpstream, false},
	}
	for _, tc := range cases {
		c := NewClient(Config{BaseURL: tc.baseURL, ModelID: "m", apiKey: secret})
		if tc.unreachable {
			// Fail the dial deterministically; the error mentions the secret to prove it is redacted.
			c.http.Transport = failingTransport{err: errors.New("dial tcp " + secret + ": connection refused")}
		}
		_, err := c.Test(context.Background())
		var llmErr *Error
		if !errors.As(err, &llmErr) || llmErr.Kind != tc.want {
			t.Errorf("%s: err = %v, want kind %s", tc.name, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "Incorrect") {
			t.Errorf("%s: error leaked upstream detail: %q", tc.name, err)
		}
	}
}

// failingTransport fails every request before any connection is attempted.
type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestCompleteRejectsMalformedSuccessOnce(t *testing.T) {
	t.Parallel()
	const secret = "sk-very-secret"
	const sentinel = "UPSTREAM-SENTINEL"
	cases := map[string]struct {
		body string
		want string
	}{
		"oversized 2xx body": {`{"choices":[{"message":{"content":"` + sentinel + `"}}],"pad":"` + strings.Repeat("x", maxResponseSize) + `"}`, "exceeded"},
		"non-JSON 2xx body":  {"<html>" + sentinel + "</html>", "malformed"},
		"empty choices":      {`{"choices":[],"echo":"` + sentinel + `"}`, "malformed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, calls := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
				_, _ = io.WriteString(w, tc.body)
			})
			req := Request{System: "s", User: "u", SchemaName: "x", Schema: map[string]any{"type": "object"}}
			_, err := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m", apiKey: secret}).Complete(context.Background(), req)
			var llmErr *Error
			if !errors.As(err, &llmErr) || llmErr.Kind != KindUpstream || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want KindUpstream containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), sentinel) {
				t.Fatalf("error leaked upstream detail: %q", err)
			}
			if len(*calls) != 1 || formatOf((*calls)[0]) != FormatJSONSchema {
				t.Fatalf("calls = %+v, want one json_schema request", *calls)
			}
		})
	}
}

func TestCompleteFallbackNonModelRejection(t *testing.T) {
	t.Parallel()
	const secret = "sk-very-secret"
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			srv, calls := mockLLM(t, func(n int, _ map[string]any, w http.ResponseWriter) {
				if n == 1 {
					http.Error(w, "response_format unsupported", http.StatusBadRequest)
					return
				}
				http.Error(w, `{"error":"bad parameter `+secret+`"}`, status)
			})
			req := Request{System: "s", User: "u", SchemaName: "x", Schema: map[string]any{"type": "object"}}
			_, err := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m", apiKey: secret}).Complete(context.Background(), req)
			var llmErr *Error
			if !errors.As(err, &llmErr) || llmErr.Kind != KindUpstream {
				t.Fatalf("err = %v, want KindUpstream", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked key: %q", err)
			}
			if len(*calls) != 2 || formatOf((*calls)[0]) != FormatJSONSchema || formatOf((*calls)[1]) != FormatJSONObject {
				t.Fatalf("calls = %+v, want schema then one json_object fallback", *calls)
			}
		})
	}
}

func TestTestAcceptsOnlyExactOKPayload(t *testing.T) {
	t.Parallel()
	const schemaRejected = "schema rejected"
	cases := map[string]struct {
		content string
		// fallback: the json_schema attempt is rejected, so the payload comes from json_object.
		fallback bool
		wantOK   bool
	}{
		"strict ok":             {content: `{"ok":true}`, wantOK: true},
		"fallback ok":           {content: "```json\n{\"ok\":true}\n```", fallback: true, wantOK: true},
		"empty object":          {content: `{}`},
		"ok false":              {content: `{"ok":false}`},
		"string ok":             {content: `{"ok":"true"}`},
		"extra key":             {content: `{"ok":true,"extra":1}`},
		"empty object fallback": {content: `{}`, fallback: true},
		"ok false fallback":     {content: `{"ok":false}`, fallback: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _ := mockLLM(t, func(n int, _ map[string]any, w http.ResponseWriter) {
				if tc.fallback && n == 1 {
					http.Error(w, schemaRejected, http.StatusBadRequest)
					return
				}
				reply(w, tc.content)
			})
			format, err := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m"}).Test(context.Background())
			if !tc.wantOK {
				var llmErr *Error
				if !errors.As(err, &llmErr) || llmErr.Kind != KindBadResponse {
					t.Fatalf("err = %v, want KindBadResponse", err)
				}
				return
			}
			wantFormat := FormatJSONSchema
			if tc.fallback {
				wantFormat = FormatJSONObject
			}
			if err != nil || format != wantFormat {
				t.Fatalf("test = %q, %v; want %q", format, err, wantFormat)
			}
		})
	}
}

func TestInterruptedBodyIsUnreachableOnce(t *testing.T) {
	t.Parallel()
	const secret = "sk-very-secret"
	const sentinel = "PARTIAL-BODY-SENTINEL"
	// Headers promise 1000 bytes, then the connection drops after a partial body.
	srv, calls := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n" +
			`{"choices":[{"message":{"content":"` + sentinel)
		_ = buf.Flush()
	})
	req := Request{System: "s", User: "u", SchemaName: "x", Schema: map[string]any{"type": "object"}}
	client := NewClient(Config{BaseURL: srv.URL + "/v1", ModelID: "m", apiKey: secret})

	for name, call := range map[string]func() error{
		"complete": func() error {
			res, err := client.Complete(context.Background(), req)
			if err == nil {
				t.Errorf("complete accepted partial result %+v", res)
			}
			return err
		},
		"test": func() error {
			_, err := client.Test(context.Background())
			return err
		},
	} {
		*calls = nil
		err := call()
		var llmErr *Error
		if !errors.As(err, &llmErr) || llmErr.Kind != KindUnreachable {
			t.Fatalf("%s: err = %v, want KindUnreachable", name, err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), sentinel) {
			t.Fatalf("%s: error leaked upstream detail: %q", name, err)
		}
		if len(*calls) != 1 || formatOf((*calls)[0]) != FormatJSONSchema {
			t.Fatalf("%s: calls = %+v, want exactly one json_schema request", name, *calls)
		}
	}
}
