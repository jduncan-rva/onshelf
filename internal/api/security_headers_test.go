package api

import (
	"net/http"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	for _, tc := range []struct {
		path, cache string
	}{
		{"/", ""},
		{"/api/v1/health", "no-store"},
		{"/api/v1/export/json", "no-store"},
		{"/api/v1/export/storygraph", "no-store"},
	} {
		res, _ := f.rest("GET", tc.path, f.adminCookie, nil)
		h := res.Header
		for k, want := range map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
			"Permissions-Policy":      "camera=(self), microphone=(), geolocation=(), payment=(), usb=()",
			"Content-Security-Policy": csp,
		} {
			if got := h.Get(k); got != want {
				t.Errorf("%s %s = %q, want %q", tc.path, k, got, want)
			}
		}
		if got := h.Get("Cache-Control"); tc.cache != "" && got != tc.cache {
			t.Errorf("%s Cache-Control = %q, want %q", tc.path, got, tc.cache)
		}
	}
	res, _ := f.rest("GET", "/api/v1/covers/"+f.workA, f.adminCookie, nil)
	if res.StatusCode == http.StatusOK && res.Header.Get("Cache-Control") != "private, max-age=86400" {
		t.Errorf("cover Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
}
