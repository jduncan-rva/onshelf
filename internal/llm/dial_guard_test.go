package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedProviderAddr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		addr    string
		blocked bool
	}{
		{"169.254.0.1", true},
		{"169.254.169.254", true},
		{"169.254.255.254", true},
		{"::ffff:169.254.169.254", true},
		{"::FFFF:a9fe:a9fe", true},
		{"fe80::1", true},
		{"fe80::1%eth0", true},
		{"febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", true},
		{"127.0.0.1", false},
		{"::1", false},
		{"::ffff:127.0.0.1", false},
		{"10.0.0.5", false},
		{"172.16.0.10", false},
		{"192.168.1.50", false},
		{"fc00::1", false},
		{"fd00::1", false},
		{"93.184.216.34", false},
	}
	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.addr)
		if got := isBlockedProviderAddr(addr); got != tc.blocked {
			t.Errorf("isBlockedProviderAddr(%s) = %v, want %v", tc.addr, got, tc.blocked)
		}
	}
	if !isBlockedProviderAddr(netip.Addr{}) {
		t.Error("expected invalid netip.Addr to be blocked")
	}
	if err := checkProviderDialAddr("tcp", "not-an-addr", nil); err == nil {
		t.Error("expected malformed dial address to be rejected")
	}
}

func TestClientsRefuseLinkLocalAtDialTime(t *testing.T) {
	t.Parallel()
	const secret = "sk-link-local-secret"
	blockedURLs := []string{
		"http://169.254.169.254/v1",
		"http://[fe80::1]/v1",
		"http://[::ffff:169.254.169.254]/v1",
	}
	clients := []struct {
		name string
		hc   *http.Client
		call func(baseURL string) error
	}{
		{
			name: "chat",
			hc:   NewClient(Config{}).http,
			call: func(u string) error {
				_, err := NewClient(Config{BaseURL: u, ModelID: "m", apiKey: secret}).Test(context.Background())
				return err
			},
		},
		{
			name: "embedding",
			hc:   NewEmbeddingClient(EmbeddingConfig{}).http,
			call: func(u string) error {
				_, err := NewEmbeddingClient(EmbeddingConfig{BaseURL: u, ModelID: "m", apiKey: secret}).EmbedQuery(context.Background(), "hello")
				return err
			},
		},
		{
			name: "rerank",
			hc:   NewRerankClient(RerankerConfig{}).http,
			call: func(u string) error {
				_, err := NewRerankClient(RerankerConfig{BaseURL: u, ModelID: "m", apiKey: secret}).Rerank(context.Background(), "q", []string{"doc"})
				return err
			},
		},
	}

	for _, c := range clients {
		tr, ok := c.hc.Transport.(*http.Transport)
		if !ok || tr.Proxy != nil {
			t.Fatalf("%s: expected *http.Transport with nil Proxy", c.name)
		}
		for _, target := range blockedURLs {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
			if err != nil {
				t.Fatalf("%s %s: build request: %v", c.name, target, err)
			}
			if _, err := c.hc.Do(req); !errors.Is(err, errBlockedLinkLocal) {
				t.Errorf("%s %s: raw dial err = %v, want errBlockedLinkLocal", c.name, target, err)
			}

			err = c.call(target)
			var llmErr *Error
			if !errors.As(err, &llmErr) || llmErr.Kind != KindUnreachable {
				t.Errorf("%s %s: client err = %v, want KindUnreachable", c.name, target, err)
				continue
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "169.254") || strings.Contains(err.Error(), "fe80") {
				t.Errorf("%s %s: error leaked details: %q", c.name, target, err)
			}
		}
	}
}

func TestClientsAllowLoopbackMockServers(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": `{"ok":true}`}}},
			})
		case "/v1/embeddings":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []any{map[string]any{"index": 0, "embedding": []float32{3, 4}}},
			})
		case "/v1/rerank":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []any{map[string]any{"index": 0, "relevance_score": 0.9}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	if !strings.HasPrefix(srv.URL, "http://127.0.0.1:") {
		t.Fatalf("expected 127.0.0.1 httptest server, got %s", srv.URL)
	}
	base := srv.URL + "/v1"
	if _, err := NewClient(Config{BaseURL: base, ModelID: "m"}).Test(context.Background()); err != nil {
		t.Errorf("chat loopback failed: %v", err)
	}
	if _, err := NewEmbeddingClient(EmbeddingConfig{BaseURL: base, ModelID: "m"}).EmbedQuery(context.Background(), "hi"); err != nil {
		t.Errorf("embedding loopback failed: %v", err)
	}
	if _, err := NewRerankClient(RerankerConfig{BaseURL: base, ModelID: "m"}).Rerank(context.Background(), "q", []string{"doc"}); err != nil {
		t.Errorf("rerank loopback failed: %v", err)
	}
}

func TestClientsShareTransportAndReuseConnection(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	clients := []*http.Client{noRedirectClient(time.Second), noRedirectClient(2 * time.Second)}
	if clients[0].Transport != clients[1].Transport {
		t.Fatal("clients do not share a transport")
	}
	for i, client := range clients {
		var reused bool
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if i == 1 && !reused {
			t.Fatal("second client did not reuse the first client's connection")
		}
	}
}
