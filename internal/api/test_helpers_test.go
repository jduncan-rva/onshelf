package api

// newTestServer builds a standalone Server with fresh shared state, mirroring
// production wiring without a tenant family binding.
func newTestServer(cfg Config) *Server {
	return newServer(cfg, newSharedState(cfg.TrustedProxies), newEndpointLimiter(), nil)
}
