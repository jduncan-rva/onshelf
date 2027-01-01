package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
)

func TestAuditConfigEvents(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := t.Context()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	admin, adminKey := createUserAndToken(t, authStore, "admin@example.test", "Admin", "admin", true)
	member, memberKey := createUserAndToken(t, authStore, "member@example.test", "Member", "member", false)

	llmStore, err := llm.NewFamilyStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	embStore, err := llm.NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	rerankStore, err := llm.NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	owState, err := openwarnings.NewControlStateStore(control)
	if err != nil {
		t.Fatal(err)
	}
	ow, err := openwarnings.NewService(ctx, openwarnings.Config{StateStore: owState, DataDir: dir, Disabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ow.Close() })
	mock := startMockAPIABS(t)
	abs, err := audiobookshelf.NewService(audiobookshelf.Config{DB: conn, Library: libStore, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	s := newTestServer(t, Config{
		AuditLogger:    slog.New(slog.NewJSONHandler(&logs, nil)),
		Auth:           authStore,
		Library:        libStore,
		Resolver:       metadata.NewResolver(metadata.Config{Disabled: true}),
		LLM:            llmStore,
		Embeddings:     embStore,
		Reranker:       rerankStore,
		OpenWarnings:   ow,
		Audiobookshelf: abs,
	})
	s.grantInstanceAdmin(t, admin.ID)

	const (
		llmKey       = "sk-audit-llm-secret"
		embeddingKey = "sk-audit-embedding-secret"
		rerankerKey  = "sk-audit-reranker-secret"
	)
	call := func(method, path, key, body string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code/100 != 2 {
			t.Fatalf("%s %s: status %d: %s", method, path, rec.Code, rec.Body.String())
		}
	}
	call("PUT", "/api/v1/household/llm", adminKey, `{"enabled":false,"base_url":"https://llm.example.test/v1","model_id":"audit-model","api_key":"`+llmKey+`"}`)
	call("PUT", "/api/v1/household/embeddings", adminKey, `{"enabled":false,"base_url":"https://embed.example.test/v1","model_id":"audit-embed","api_key":"`+embeddingKey+`"}`)
	call("PUT", "/api/v1/household/reranker", adminKey, `{"enabled":false,"base_url":"https://rerank.example.test/v1","model_id":"audit-rerank","api_key":"`+rerankerKey+`"}`)
	call("PUT", "/api/v1/household/openwarnings", adminKey, `{"enabled":false}`)
	call("PUT", "/api/v1/household/search-links", adminKey, `{"links":[{"label":"Library","url_template":"https://catalog.example.test/?q={query}"}]}`)
	call("PUT", "/api/v1/audiobookshelf", memberKey, `{"server_url":"`+mock.srv.URL+`/","token":"`+testAliceSecret+`"}`)
	call("DELETE", "/api/v1/audiobookshelf", memberKey, "")

	type record struct {
		Msg       string `json:"msg"`
		Event     string `json:"event"`
		Outcome   string `json:"outcome"`
		ActorID   string `json:"actor_id"`
		ActorRole string `json:"actor_role"`
		TargetID  string `json:"target_id"`
	}
	var got []record
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode audit record %q: %v", line, err)
		}
		got = append(got, rec)
	}
	adminRec := func(event string) record {
		return record{Msg: "audit", Event: event, Outcome: "success", ActorID: admin.ID, ActorRole: "admin"}
	}
	memberRec := func(event string) record {
		return record{Msg: "audit", Event: event, Outcome: "success", ActorID: member.ID, ActorRole: "member", TargetID: member.ID}
	}
	want := []record{
		adminRec("settings.llm.update"),
		adminRec("settings.embedding.update"),
		adminRec("settings.reranker.update"),
		adminRec("settings.openwarnings.update"),
		adminRec("settings.search_links.update"),
		memberRec("audiobookshelf.link"),
		memberRec("audiobookshelf.unlink"),
	}
	if len(got) != len(want) {
		t.Fatalf("got %d audit records, want %d:\n%s", len(got), len(want), logs.String())
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("record %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, secret := range []string{llmKey, embeddingKey, rerankerKey, testAliceSecret, adminKey, memberKey} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("audit output contains secret %q", secret)
		}
	}
}
