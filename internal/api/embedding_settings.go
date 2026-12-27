package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/llm"
)

const embeddingTestInput = "OnShelf embedding connection test"

func (s *Server) handleGetEmbeddingSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.cfg.Embeddings.Get(r.Context())
	if err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutEmbeddingSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool    `json:"enabled"`
		BaseURL string  `json:"base_url"`
		ModelID string  `json:"model_id"`
		APIKey  *string `json:"api_key"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	st, err := s.cfg.Embeddings.Save(r.Context(), llm.EmbeddingUpdate{
		Enabled: body.Enabled,
		BaseURL: body.BaseURL,
		ModelID: body.ModelID,
		APIKey:  body.APIKey,
	})
	if err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	s.audit(r, "settings.embedding.update", "success", "")
	if st.Enabled {
		s.wake(r.Context(), WorkerEmbeddingIndexer)
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTestEmbeddingSettings(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	cfg, err := s.cfg.Embeddings.Config(r.Context())
	if err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	if cfg.BaseURL == "" || cfg.ModelID == "" {
		writeErr(w, http.StatusConflict, "save base_url and model_id before testing the connection")
		return
	}
	vec, err := llm.NewEmbeddingClient(cfg).EmbedQuery(r.Context(), embeddingTestInput)
	if err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model_id": cfg.ModelID, "dimensions": len(vec)})
}

// handleBackfillEmbeddings clears recorded failures (including given-up works),
// reports how many works the indexer will embed under the current embedding space, and wakes it.
func (s *Server) handleBackfillEmbeddings(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	st, err := s.cfg.Embeddings.Get(r.Context())
	if err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	if !st.Enabled {
		writeErr(w, http.StatusConflict, "enable embeddings before backfilling")
		return
	}
	if _, err := s.cfg.Library.ResetWorkEmbeddingFailures(r.Context()); err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	jobs, err := s.cfg.Library.ListWorkEmbeddingJobs(r.Context(), llm.EmbeddingSpaceID(st.BaseURL, st.ModelID), 0)
	if err != nil {
		writeEmbeddingErr(w, err)
		return
	}
	s.wake(r.Context(), WorkerEmbeddingIndexer)
	writeJSON(w, http.StatusAccepted, map[string]int{"queued": len(jobs)})
}

func writeEmbeddingErr(w http.ResponseWriter, err error) {
	var llmErr *llm.Error
	switch {
	case errors.As(err, &llmErr):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": llmErr.Message, "code": string(llmErr.Kind)})
	case errors.Is(err, llm.ErrInvalidInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, llm.ErrEmbeddingDecrypt):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		log.Printf("embedding settings: %v", err)
		writeErr(w, http.StatusInternalServerError, "embedding settings operation failed")
	}
}

func (s *Server) registerEmbeddingRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/household/embeddings", s.requireAdmin(s.handleGetEmbeddingSettings))
	m.HandleFunc("PUT /api/v1/household/embeddings", s.requireInstanceAdmin(denyAccessTokens(requireJSON(s.handlePutEmbeddingSettings))))
	m.HandleFunc("POST /api/v1/household/embeddings/test", s.requireInstanceAdmin(s.handleTestEmbeddingSettings))
	m.HandleFunc("POST /api/v1/household/embeddings/backfill", s.requireAdmin(s.rateLimit(rateClassLLM, s.handleBackfillEmbeddings)))
}
