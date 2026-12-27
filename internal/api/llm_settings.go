package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/llm"
)

func (s *Server) handleGetLLMSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.cfg.LLM.Get(r.Context())
	if err != nil {
		writeLLMErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutLLMSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled           bool    `json:"enabled"`
		BaseURL           string  `json:"base_url"`
		ModelID           string  `json:"model_id"`
		SuppressReasoning bool    `json:"suppress_reasoning"`
		APIKey            *string `json:"api_key"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	st, err := s.cfg.LLM.Save(r.Context(), llm.Update{
		Enabled:           body.Enabled,
		BaseURL:           body.BaseURL,
		ModelID:           body.ModelID,
		SuppressReasoning: body.SuppressReasoning,
		APIKey:            body.APIKey,
	})
	if err != nil {
		writeLLMErr(w, err)
		return
	}
	s.audit(r, "settings.llm.update", "success", "")
	if st.Enabled {
		s.wake(r.Context(), WorkerExtractor)
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTestLLMSettings(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	cfg, err := s.cfg.LLM.Config(r.Context())
	if err != nil {
		writeLLMErr(w, err)
		return
	}
	if cfg.BaseURL == "" || cfg.ModelID == "" {
		writeErr(w, http.StatusConflict, "save base_url and model_id before testing the connection")
		return
	}
	format, err := llm.NewClient(cfg).Test(r.Context())
	if err != nil {
		writeLLMErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "response_format": format})
}

func writeLLMErr(w http.ResponseWriter, err error) {
	var llmErr *llm.Error
	switch {
	case errors.As(err, &llmErr):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": llmErr.Message, "code": string(llmErr.Kind)})
	case errors.Is(err, llm.ErrInvalidInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, llm.ErrDecrypt):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		log.Printf("llm settings: %v", err)
		writeErr(w, http.StatusInternalServerError, "llm settings operation failed")
	}
}

func (s *Server) registerLLMRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/household/llm", s.requireAdmin(s.handleGetLLMSettings))
	m.HandleFunc("PUT /api/v1/household/llm", s.requireInstanceAdmin(denyAccessTokens(requireJSON(s.handlePutLLMSettings))))
	m.HandleFunc("POST /api/v1/household/llm/test", s.requireInstanceAdmin(s.handleTestLLMSettings))
}
