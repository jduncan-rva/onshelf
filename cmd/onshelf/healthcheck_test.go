package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestResolveListenAddr(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "defaults_to_8085", env: map[string]string{}, want: ":8085"},
		{name: "uses_port_fallback", env: map[string]string{"PORT": "10000"}, want: ":10000"},
		{name: "onshelf_addr_beats_port", env: map[string]string{"ONSHELF_ADDR": "127.0.0.1:9000", "PORT": "10000"}, want: "127.0.0.1:9000"},
		{name: "trims_whitespace", env: map[string]string{"PORT": " 8091 "}, want: ":8091"},
		{name: "blank_onshelf_addr_falls_back_to_port", env: map[string]string{"ONSHELF_ADDR": "   ", "PORT": "8092"}, want: ":8092"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := resolveListenAddr(func(k string) string { return tc.env[k] })
			if got != tc.want {
				t.Fatalf("resolveListenAddr()=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestDefaultHealthURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		env     map[string]string
		want    string
		wantErr bool
	}{
		{name: "default_8085", env: map[string]string{}, want: "http://127.0.0.1:8085/api/v1/health"},
		{name: "all_ipv4_maps_loopback", env: map[string]string{"ONSHELF_ADDR": "0.0.0.0:8089"}, want: "http://127.0.0.1:8089/api/v1/health"},
		{name: "explicit_loopback_preserved", env: map[string]string{"ONSHELF_ADDR": "127.0.0.1:8089"}, want: "http://127.0.0.1:8089/api/v1/health"},
		{name: "ipv6_wildcard_maps_loopback", env: map[string]string{"ONSHELF_ADDR": "[::]:8089"}, want: "http://127.0.0.1:8089/api/v1/health"},
		{name: "port_env_fallback", env: map[string]string{"PORT": "10000"}, want: "http://127.0.0.1:10000/api/v1/health"},
		{name: "onshelf_addr_beats_port", env: map[string]string{"ONSHELF_ADDR": "127.0.0.2:9001", "PORT": "10000"}, want: "http://127.0.0.2:9001/api/v1/health"},
		{name: "hostname_preserved", env: map[string]string{"ONSHELF_ADDR": "localhost:8089"}, want: "http://localhost:8089/api/v1/health"},
		{name: "unscoped_ipv6_preserved", env: map[string]string{"ONSHELF_ADDR": "[::1]:8089"}, want: "http://[::1]:8089/api/v1/health"},
		{name: "invalid_addr_fails", env: map[string]string{"ONSHELF_ADDR": "no-port"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := defaultHealthURL(func(k string) string { return tc.env[k] })
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("defaultHealthURL()=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestDefaultHealthURLScopedIPv6(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		addr     string
		wantURL  string
		wantHost string
		wantPort string
	}{
		{
			name:     "link_local_eth0",
			addr:     "[fe80::1%eth0]:8080",
			wantURL:  "http://[fe80::1%25eth0]:8080/api/v1/health",
			wantHost: "fe80::1%eth0",
			wantPort: "8080",
		},
		{
			name:     "link_local_numeric_zone",
			addr:     "[fe80::1%25]:8080",
			wantURL:  "http://[fe80::1%2525]:8080/api/v1/health",
			wantHost: "fe80::1%25",
			wantPort: "8080",
		},
		{
			name:     "link_local_vlan_zone",
			addr:     "[fe80::abcd%eth0.100]:9090",
			wantURL:  "http://[fe80::abcd%25eth0.100]:9090/api/v1/health",
			wantHost: "fe80::abcd%eth0.100",
			wantPort: "9090",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := defaultHealthURL(func(k string) string {
				if k == "ONSHELF_ADDR" {
					return tc.addr
				}
				return ""
			})
			if err != nil {
				t.Fatalf("defaultHealthURL(%q) unexpected error: %v", tc.addr, err)
			}
			if got != tc.wantURL {
				t.Fatalf("defaultHealthURL(%q)=%q, want %q", tc.addr, got, tc.wantURL)
			}
			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatalf("url.Parse(%q) failed: %v", got, err)
			}
			if parsed.Hostname() != tc.wantHost {
				t.Fatalf("parsed.Hostname()=%q, want %q", parsed.Hostname(), tc.wantHost)
			}
			if parsed.Port() != tc.wantPort {
				t.Fatalf("parsed.Port()=%q, want %q", parsed.Port(), tc.wantPort)
			}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, got, nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext(%q) failed: %v", got, err)
			}
			if req.URL.Hostname() != tc.wantHost {
				t.Fatalf("req.URL.Hostname()=%q, want %q", req.URL.Hostname(), tc.wantHost)
			}
			if req.URL.Port() != tc.wantPort {
				t.Fatalf("req.URL.Port()=%q, want %q", req.URL.Port(), tc.wantPort)
			}
		})
	}
}

func TestCheckHealth(t *testing.T) {
	t.Parallel()

	t.Run("ok", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}))
		t.Cleanup(srv.Close)

		if err := checkHealth(context.Background(), srv.Client(), srv.URL); err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
	})

	t.Run("degraded_status", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"status":"degraded"}`))
		}))
		t.Cleanup(srv.Close)

		err := checkHealth(context.Background(), srv.Client(), srv.URL)
		if err == nil || !strings.Contains(err.Error(), `reported status "degraded"`) {
			t.Fatalf("expected degraded status error, got %v", err)
		}
	})

	t.Run("http_500", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)

		err := checkHealth(context.Background(), srv.Client(), srv.URL)
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("expected HTTP 500 error, got %v", err)
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not json"))
		}))
		t.Cleanup(srv.Close)

		err := checkHealth(context.Background(), srv.Client(), srv.URL)
		if err == nil || !strings.Contains(err.Error(), "decode healthcheck response") {
			t.Fatalf("expected decode error, got %v", err)
		}
	})

	t.Run("closed_server", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		t.Cleanup(cancel)
		if err := checkHealth(ctx, srv.Client(), url); err == nil {
			t.Fatal("expected error for closed server")
		}
	})
}
