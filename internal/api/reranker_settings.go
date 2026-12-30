package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/llm"
)

const rerankTestQuery = "books about space travel"

var rerankTestDocuments = []string{
	"A cookbook of simple weeknight pasta recipes.",
	"A novel about astronauts on a long voyage between planets.",
}

func (s *Server) handleGetRerankerSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.cfg.Reranker.Get(r.Context())
	if err != nil {
		writeRerankerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutRerankerSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool    `json:"enabled"`
		BaseURL string  `json:"base_url"`
		ModelID string  `json:"model_id"`
		APIKey  *string `json:"api_key"`
	}
	if err := decodeJSONLimit(r, &body, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	st, err := s.cfg.Reranker.Save(r.Context(), llm.RerankerUpdate{
		Enabled: body.Enabled,
		BaseURL: body.BaseURL,
		ModelID: body.ModelID,
		APIKey:  body.APIKey,
	})
	if err != nil {
		writeRerankerErr(w, err)
		return
	}
	s.audit(r, "settings.reranker.update", "success", "")
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTestRerankerSettings(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	cfg, err := s.cfg.Reranker.Config(r.Context())
	if err != nil {
		writeRerankerErr(w, err)
		return
	}
	if cfg.BaseURL == "" || cfg.ModelID == "" {
		writeErr(w, http.StatusConflict, "save base_url and model_id before testing the connection")
		return
	}
	scores, err := llm.NewRerankClient(cfg).Rerank(r.Context(), rerankTestQuery, rerankTestDocuments)
	if err != nil {
		writeRerankerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model_id": cfg.ModelID, "results": len(scores)})
}

func writeRerankerErr(w http.ResponseWriter, err error) {
	var llmErr *llm.Error
	switch {
	case errors.As(err, &llmErr):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": llmErr.Message, "code": string(llmErr.Kind)})
	case errors.Is(err, llm.ErrInvalidInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, llm.ErrRerankerDecrypt):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		log.Printf("reranker settings: %v", err)
		writeErr(w, http.StatusInternalServerError, "reranker settings operation failed")
	}
}

func (s *Server) registerRerankerRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/household/reranker", s.requireAdmin(s.handleGetRerankerSettings))
	m.HandleFunc("PUT /api/v1/household/reranker", s.requireInstanceAdmin(denyAccessTokens(requireJSON(s.handlePutRerankerSettings))))
	m.HandleFunc("POST /api/v1/household/reranker/test", s.requireInstanceAdmin(s.handleTestRerankerSettings))
}
