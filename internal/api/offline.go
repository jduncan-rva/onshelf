package api

import (
	"net/http"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
)

type offlineSnapshot struct {
	FamilyID         string                `json:"family_id"`
	UserID           string                `json:"user_id"`
	SessionExpiresAt int64                 `json:"session_expires_at"`
	SyncedAt         int64                 `json:"synced_at"`
	Works            []library.OfflineWork `json:"works"`
}

func (s *Server) handleOfflineSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := r.Cookie(auth.SessionCookieName)
	if err != nil {
		mapErr(w, auth.ErrUnauthorized)
		return
	}
	user, expiresAt, err := s.cfg.Auth.AuthenticateSessionWithExpiry(r.Context(), cookie.Value)
	if err != nil {
		mapErr(w, err)
		return
	}
	works, err := s.cfg.Library.OfflineWorks(r.Context(), user.ID)
	if err != nil {
		writeInternalErr(w, err)
		return
	}
	syncedAt := time.Now().UnixMilli()
	if expiresAt <= syncedAt {
		mapErr(w, auth.ErrUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, offlineSnapshot{
		FamilyID: s.familyID(), UserID: user.ID, SessionExpiresAt: expiresAt, SyncedAt: syncedAt, Works: works,
	})
}
