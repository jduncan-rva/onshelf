// Package discover generates and verifies per-user book recommendations
// using the household LLM and Open Library search.
package discover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

const (
	discoverInterval        = time.Hour
	discoverDBTimeout       = 5 * time.Second
	discoverSuggestionCount = 12
	discoverUserTimeout     = 3 * time.Minute
	discoverReasonMaxRunes  = 200
	discoverTimeoutError    = "Discover refresh timed out"
	discoverDisabledError   = "LLM provider is disabled"
	resolverDisabledError   = "Open Library metadata lookup is disabled"
	resolverSearchError     = "Open Library verification failed"
)

const discoverSystemPrompt = `You recommend books for one reader based strictly on their non-prose taste profile.
Return 12 distinct book suggestions that fit the reader's genres, ratings, moods, pace, worked/dragged facets, keep signals, and DNF reasons.
Do not suggest any book already listed in the reader's profile.
For each suggestion, provide:
- title: the book's title
- author: the primary author's name
- reason: one concise sentence (at most 140 characters) tying the pick back to the reader's moods, facets, or favorite books.`

type suggestion struct {
	Title  string `json:"title"`
	Author string `json:"author"`
	Reason string `json:"reason"`
}

// Worker periodically refreshes due users' Discover rails in the background.
// It wakes at startup, on Notify, and on an hourly tick.
type Worker struct {
	lib      *library.Store
	settings *llm.Store
	resolver *metadata.Resolver
	wake     chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	// userTimeout bounds one user's LLM call plus Open Library verification.
	userTimeout time.Duration
}

// NewWorker constructs a Discover background worker.
func NewWorker(lib *library.Store, settings *llm.Store, resolver *metadata.Resolver) *Worker {
	ctx, cancel := context.WithCancel(context.Background())
	return &Worker{
		lib:         lib,
		settings:    settings,
		resolver:    resolver,
		wake:        make(chan struct{}, 1),
		ctx:         ctx,
		cancel:      cancel,
		userTimeout: discoverUserTimeout,
	}
}

func (w *Worker) Start() {
	w.wg.Add(1)
	go w.loop()
}

func (w *Worker) Stop() {
	w.cancel()
	w.wg.Wait()
}

// Notify wakes the worker without blocking; it is safe on a nil Worker.
func (w *Worker) Notify() {
	if w == nil {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) loop() {
	defer w.wg.Done()
	ticker := time.NewTicker(discoverInterval)
	defer ticker.Stop()
	w.ProcessPending()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.wake:
			w.ProcessPending()
		case <-ticker.C:
			w.ProcessPending()
		}
	}
}

// ProcessPending refreshes every user currently due for Discover regeneration.
func (w *Worker) ProcessPending() {
	due, err := w.lib.ListDueDiscoverUsers(w.ctx)
	if err != nil {
		if w.ctx.Err() == nil {
			log.Printf("discover worker: list due users: %v", err)
		}
		return
	}
	if len(due) == 0 {
		return
	}
	client, failure, err := w.client()
	if err != nil {
		if w.ctx.Err() == nil {
			log.Printf("discover worker: load llm settings: %v", err)
		}
		return
	}
	for _, user := range due {
		if w.ctx.Err() != nil {
			return
		}
		w.processUser(user.UserID, client, failure)
	}
}

func (w *Worker) processUser(userID string, client *llm.Client, llmFailure string) {
	profile, err := w.lib.GetDiscoverProfile(w.ctx, userID)
	if err != nil {
		if w.ctx.Err() == nil {
			log.Printf("discover worker: load profile %s: %v", userID, err)
		}
		return
	}
	if profile.HistoryCount < library.DiscoverMinHistory {
		w.recordStatus(userID, library.DiscoverStatusInsufficientHistory, "", profile.HistoryCount)
		return
	}
	if client == nil {
		w.recordStatus(userID, library.DiscoverStatusUnavailable, llmFailure, profile.HistoryCount)
		return
	}
	if w.resolver == nil || !w.resolver.Enabled() {
		w.recordStatus(userID, library.DiscoverStatusUnavailable, resolverDisabledError, profile.HistoryCount)
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, w.userTimeout)
	defer cancel()
	suggestions, msg := suggest(ctx, client, profile)
	if w.ctx.Err() != nil {
		return
	}
	if ctx.Err() != nil {
		w.recordTimeout(userID, profile.HistoryCount)
		return
	}
	if msg != "" {
		log.Printf("discover worker: suggest %s: %s", userID, msg)
		w.recordStatus(userID, library.DiscoverStatusUnavailable, msg, profile.HistoryCount)
		return
	}
	verified, err := w.verifySuggestions(ctx, userID, suggestions)
	if w.ctx.Err() != nil {
		return
	}
	if ctx.Err() != nil {
		w.recordTimeout(userID, profile.HistoryCount)
		return
	}
	if len(verified) == 0 && err != nil {
		w.recordStatus(userID, library.DiscoverStatusUnavailable, resolverSearchError, profile.HistoryCount)
		return
	}
	w.replaceCandidates(userID, verified, profile.HistoryCount, err != nil)
}

func (w *Worker) client() (*llm.Client, string, error) {
	if w.settings == nil {
		return nil, discoverDisabledError, nil
	}
	cfg, err := w.settings.Config(w.ctx)
	switch {
	case errors.Is(err, llm.ErrDecrypt):
		return nil, err.Error(), nil
	case err != nil:
		return nil, "", err
	case !cfg.Enabled:
		return nil, discoverDisabledError, nil
	}
	return llm.NewClient(cfg), "", nil
}

func (w *Worker) recordTimeout(userID string, historyCount int) {
	log.Printf("discover worker: user %s timed out after %s", userID, w.userTimeout)
	w.recordStatus(userID, library.DiscoverStatusUnavailable, discoverTimeoutError, historyCount)
}

func (w *Worker) verifySuggestions(ctx context.Context, userID string, suggestions []suggestion) ([]library.DiscoverCandidate, error) {
	seen := make(map[string]bool, len(suggestions))
	out := make([]library.DiscoverCandidate, 0, len(suggestions))
	var firstErr error
	for _, s := range suggestions {
		title := strings.TrimSpace(s.Title)
		author := strings.TrimSpace(s.Author)
		if title == "" || author == "" {
			continue
		}
		key := library.WorkNormalizedKey(title, author)
		if seen[key] {
			continue
		}
		seen[key] = true
		cand, ok, err := w.verifyOne(ctx, userID, title, author, s.Reason)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			firstErr = errors.Join(firstErr, err)
			continue
		}
		if ok {
			out = append(out, cand)
		}
	}
	return out, firstErr
}

func (w *Worker) verifyOne(ctx context.Context, userID, title, author, reason string) (library.DiscoverCandidate, bool, error) {
	results, err := w.resolver.Search(ctx, title+" "+author)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("discover worker: verify suggestion %s: %v", userID, err)
		}
		return library.DiscoverCandidate{}, false, err
	}
	cb, ok := matchOpenLibrary(title, author, results)
	if !ok {
		return library.DiscoverCandidate{}, false, nil
	}
	return library.DiscoverCandidate{
		Title:              cb.Title,
		Authors:            cb.Authors,
		OpenLibraryWorkKey: cb.OpenLibraryWorkKey,
		ISBN10:             cb.ISBN10,
		ISBN13:             cb.ISBN13,
		CoverURL:           cb.CoverURL,
		FirstPublishedYear: cb.FirstPublishedYear,
		Reason:             truncateRunes(strings.Join(strings.Fields(reason), " "), discoverReasonMaxRunes),
	}, true, nil
}

func (w *Worker) recordStatus(userID, status, lastError string, historyCount int) {
	if w.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, discoverDBTimeout)
	defer cancel()
	if err := w.lib.SetDiscoverStatus(ctx, userID, status, lastError, historyCount); err != nil && w.ctx.Err() == nil {
		log.Printf("discover worker: set status %s (%s): %v", userID, status, err)
	}
}

func (w *Worker) replaceCandidates(userID string, candidates []library.DiscoverCandidate, historyCount int, hadSearchErr bool) {
	if w.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, discoverDBTimeout)
	defer cancel()
	if !hadSearchErr {
		if err := w.lib.ReplaceDiscoverCandidates(ctx, userID, candidates, historyCount); err != nil && w.ctx.Err() == nil {
			log.Printf("discover worker: replace candidates %s: %v", userID, err)
		}
		return
	}
	replaced, err := w.lib.ReplaceDiscoverCandidatesIfAny(ctx, userID, candidates, historyCount)
	if err != nil {
		if w.ctx.Err() == nil {
			log.Printf("discover worker: replace candidates %s: %v", userID, err)
		}
		return
	}
	if !replaced {
		w.recordStatus(userID, library.DiscoverStatusUnavailable, resolverSearchError, historyCount)
	}
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:max]))
}

func matchOpenLibrary(wantTitle, wantAuthor string, results []library.CandidateBook) (library.CandidateBook, bool) {
	wantFull := normalizeMatchTitle(wantTitle)
	wantBase := normalizeMatchTitle(stripSubtitle(wantTitle))
	na := normalizeMatchAuthor(wantAuthor)
	if wantFull == "" || na == "" {
		return library.CandidateBook{}, false
	}
	var best library.CandidateBook
	found := false
	for _, cb := range results {
		if cb.Source != "openlibrary" || strings.TrimSpace(cb.OpenLibraryWorkKey) == "" {
			continue
		}
		if !titlesMatch(wantFull, wantBase, cb.Title) || !hasAuthor(cb.Authors, na) {
			continue
		}
		if !found || candidateScore(cb) > candidateScore(best) {
			best = cb
			found = true
		}
	}
	return best, found
}

func titlesMatch(wantFull, wantBase, gotTitle string) bool {
	gotFull := normalizeMatchTitle(gotTitle)
	if gotFull == "" {
		return false
	}
	if gotFull == wantFull || gotFull == wantBase {
		return true
	}
	return normalizeMatchTitle(stripSubtitle(gotTitle)) == wantFull
}

func stripSubtitle(raw string) string {
	if head, _, ok := strings.Cut(raw, ":"); ok && strings.TrimSpace(head) != "" {
		return head
	}
	return raw
}

func normalizeMatchTitle(raw string) string {
	return library.SortTitle(library.NormalizeText(raw))
}

func normalizeMatchAuthor(raw string) string {
	tokens := strings.Fields(library.NormalizeText(raw))
	out := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		if !isASCIIInitial(tokens[i]) {
			out = append(out, tokens[i])
			continue
		}
		j := i + 1
		for j < len(tokens) && isASCIIInitial(tokens[j]) {
			j++
		}
		out = append(out, strings.Join(tokens[i:j], ""))
		i = j - 1
	}
	return strings.Join(out, " ")
}

func isASCIIInitial(tok string) bool {
	return len(tok) == 1 && tok[0] >= 'a' && tok[0] <= 'z'
}

func hasAuthor(authors []string, normWant string) bool {
	for _, a := range authors {
		if normalizeMatchAuthor(a) == normWant {
			return true
		}
	}
	return false
}

func candidateScore(cb library.CandidateBook) int {
	score := 0
	if cb.CoverURL != "" {
		score += 2
	}
	if cb.ISBN13 != "" || cb.ISBN10 != "" {
		score++
	}
	return score
}

func suggest(ctx context.Context, client *llm.Client, profile *library.DiscoverProfile) ([]suggestion, string) {
	payload, err := json.Marshal(profile)
	if err != nil {
		return nil, "encode discover profile failed"
	}
	res, err := client.Complete(ctx, llm.Request{
		System:     discoverSystemPrompt,
		User:       string(payload),
		SchemaName: "discover_suggestions",
		Schema:     suggestionsSchema(),
	})
	var llmErr *llm.Error
	switch {
	case errors.As(err, &llmErr):
		return nil, llmErr.Message
	case err != nil:
		return nil, "llm request failed"
	}
	dec := json.NewDecoder(bytes.NewReader(res.Content))
	dec.DisallowUnknownFields()
	var out struct {
		Suggestions []suggestion `json:"suggestions"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, "model returned recommendations that do not match the schema"
	}
	if len(out.Suggestions) == 0 {
		return nil, "model returned no recommendations"
	}
	if len(out.Suggestions) > discoverSuggestionCount {
		out.Suggestions = out.Suggestions[:discoverSuggestionCount]
	}
	return out.Suggestions, ""
}

func suggestionsSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"suggestions": map[string]any{
				"type":     "array",
				"maxItems": discoverSuggestionCount,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title":  map[string]any{"type": "string"},
						"author": map[string]any{"type": "string"},
						"reason": map[string]any{"type": "string", "description": "one concise sentence, at most 140 characters"},
					},
					"required":             []string{"title", "author", "reason"},
					"additionalProperties": false,
				},
			},
		},
		"required":             []string{"suggestions"},
		"additionalProperties": false,
	}
}
