package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// audit emits only explicitly selected, non-secret security event fields.
func (s *Server) audit(r *http.Request, event, outcome, target string, extra ...any) {
	logger := s.cfg.AuditLogger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	attrs := []any{"event", event, "outcome", outcome, "client_ip", clientAddr(r, s.cfg.TrustedProxies)}
	if id := auditFamilyID(r.Context()); id != "" {
		attrs = append(attrs, "family_id", id)
	}
	if u := currentUser(r); u != nil {
		attrs = append(attrs, "actor_id", u.ID, "actor_role", u.Role)
	}
	if target != "" {
		attrs = append(attrs, "target_id", target)
	}
	attrs = append(attrs, extra...)
	logger.InfoContext(r.Context(), "audit", attrs...)
}

type auditFamilyKey struct{}

// withAuditFamily records the family a request acts in for audit records.
func withAuditFamily(r *http.Request, familyID string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), auditFamilyKey{}, familyID))
}

func auditFamilyID(ctx context.Context) string {
	id, _ := ctx.Value(auditFamilyKey{}).(string)
	return id
}

func accountFingerprint(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return fmt.Sprintf("%x", sum[:8])
}
