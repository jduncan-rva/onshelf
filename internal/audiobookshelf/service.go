package audiobookshelf

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	DefaultPollInterval = 15 * time.Minute
	DefaultSyncTimeout  = 2 * time.Minute
)

// Config configures the per-user Audiobookshelf connector service.
type Config struct {
	DB             *sql.DB
	Library        *library.Store
	DataDir        string
	AllowedURLsEnv string
	AllowedURLs    []string
	HTTPClient     *http.Client
	PollInterval   time.Duration
	SyncTimeout    time.Duration
	Now            func() time.Time
	OnWorksSynced  func()
}

type userLock struct {
	ch             chan struct{}
	bgMu           sync.Mutex
	bgCancel       context.CancelFunc
	preemptWaiters int
}

func newUserLock() *userLock {
	return &userLock{ch: make(chan struct{}, 1)}
}

func (l *userLock) tryLock() bool {
	select {
	case l.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l *userLock) lockPreemptBackground(ctx context.Context) error {
	l.bgMu.Lock()
	l.preemptWaiters++
	cancel := l.bgCancel
	l.bgMu.Unlock()
	defer func() {
		l.bgMu.Lock()
		l.preemptWaiters--
		l.bgMu.Unlock()
	}()
	if cancel != nil {
		cancel()
	}
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *userLock) setBackgroundCancel(cancel context.CancelFunc) {
	l.bgMu.Lock()
	l.bgCancel = cancel
	shouldCancel := cancel != nil && l.preemptWaiters > 0
	l.bgMu.Unlock()
	if shouldCancel {
		cancel()
	}
}

func (l *userLock) unlock() {
	<-l.ch
}

// Service coordinates encrypted per-user credentials, periodic polling, and manual syncs.
type Service struct {
	creds         *CredentialStore
	library       *library.Store
	client        *Client
	pollInterval  time.Duration
	syncTimeout   time.Duration
	now           func() time.Time
	onWorksSynced func()

	locksMu   sync.Mutex
	userLocks map[string]*userLock

	lifecycleMu sync.Mutex
	started     bool
	stopping    chan struct{}
	stopOnce    sync.Once
	cancelLoop  context.CancelFunc
	wg          sync.WaitGroup
}

// NewService validates operator allowlist configuration, initializes at-rest encryption, and returns a Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.DB == nil {
		return nil, fmt.Errorf("audiobookshelf service: nil database")
	}
	if cfg.Library == nil {
		return nil, fmt.Errorf("audiobookshelf service: nil library store")
	}
	allowed := cfg.AllowedURLs
	if cfg.AllowedURLsEnv != "" || len(allowed) == 0 {
		parsed, err := ParseAllowedURLs(cfg.AllowedURLsEnv)
		if err != nil {
			return nil, err
		}
		allowed = parsed
	}
	client, err := NewClient(allowed, cfg.HTTPClient)
	if err != nil {
		return nil, err
	}
	creds, err := NewCredentialStore(context.Background(), cfg.DB, cfg.DataDir)
	if err != nil {
		return nil, err
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	creds.now = nowFn

	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	syncTimeout := cfg.SyncTimeout
	if syncTimeout <= 0 {
		syncTimeout = DefaultSyncTimeout
	}

	return &Service{
		creds:         creds,
		library:       cfg.Library,
		client:        client,
		pollInterval:  pollInterval,
		syncTimeout:   syncTimeout,
		now:           nowFn,
		onWorksSynced: cfg.OnWorksSynced,
		userLocks:     make(map[string]*userLock),
		stopping:      make(chan struct{}),
	}, nil
}

// Enabled reports whether at least one operator-approved Audiobookshelf base URL is configured.
func (s *Service) Enabled() bool {
	return len(s.client.AllowedURLs()) > 0
}

// AllowedServerURLs returns the canonical operator-approved Audiobookshelf base URLs.
func (s *Service) AllowedServerURLs() []string {
	return s.client.AllowedURLs()
}

// Start launches the background polling loop (initial pass + fixed interval) when enabled.
func (s *Service) Start() {
	if !s.Enabled() {
		return
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.started || s.isStopping() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelLoop = cancel
	s.started = true
	s.wg.Add(1)
	go s.pollLoop(ctx)
}

// Stop cancels the background polling worker and blocks until in-flight polling exits.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopping)
		s.lifecycleMu.Lock()
		cancel := s.cancelLoop
		s.lifecycleMu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
	s.wg.Wait()
}

func (s *Service) isStopping() bool {
	select {
	case <-s.stopping:
		return true
	default:
		return false
	}
}

func (s *Service) pollLoop(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	s.PollAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.PollAll(ctx)
		}
	}
}

// PollAll syncs all linked users sequentially, continuing to remaining users if one fails.
func (s *Service) PollAll(ctx context.Context) {
	if !s.Enabled() || !s.pollActive(ctx) {
		return
	}
	userIDs, err := s.creds.ListLinkedUserIDs(ctx)
	if err != nil {
		if s.pollActive(ctx) {
			log.Printf("audiobookshelf: list linked users failed")
		}
		return
	}
	for _, uid := range userIDs {
		if !s.pollActive(ctx) {
			return
		}
		s.pollUser(ctx, uid)
	}
}

func (s *Service) pollActive(ctx context.Context) bool {
	return ctx.Err() == nil && !s.isStopping()
}

func (s *Service) pollUser(ctx context.Context, userID string) {
	_, err := s.syncUser(ctx, userID, true)
	if err == nil || isExpectedBackgroundErr(err) {
		return
	}
	log.Printf("audiobookshelf: background sync failed for user %s: %s", userID, sanitizeSyncError(err))
}

func isExpectedBackgroundErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, ErrBusy) || errors.Is(err, ErrNotLinked)
}

func (s *Service) lockForUser(userID string) *userLock {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	ul, ok := s.userLocks[userID]
	if !ok {
		ul = newUserLock()
		s.userLocks[userID] = ul
	}
	return ul
}

// Status returns the redacted connector status for userID.
func (s *Service) Status(ctx context.Context, userID string) (Status, error) {
	return s.creds.GetStatus(ctx, userID, s.client.AllowedURLs())
}

// SaveCredentials validates, encrypts, and stores serverURL and token for userID.
func (s *Service) SaveCredentials(ctx context.Context, userID, serverURL, token string) (Status, error) {
	cleanToken, err := validateBearerToken(token)
	if err != nil {
		return Status{}, err
	}
	canonicalURL, err := s.client.ValidateBaseURL(serverURL)
	if err != nil {
		return Status{}, err
	}
	ul := s.lockForUser(userID)
	if err := ul.lockPreemptBackground(ctx); err != nil {
		return Status{}, err
	}
	defer ul.unlock()

	return s.creds.Save(ctx, userID, canonicalURL, cleanToken, s.client.AllowedURLs())
}

// DeleteCredentials removes stored credentials for userID while retaining imported runs.
func (s *Service) DeleteCredentials(ctx context.Context, userID string) error {
	ul := s.lockForUser(userID)
	if err := ul.lockPreemptBackground(ctx); err != nil {
		return err
	}
	defer ul.unlock()

	return s.creds.Delete(ctx, userID)
}

// TestConnection verifies stored credentials against GET /api/me without importing runs.
func (s *Service) TestConnection(ctx context.Context, userID string) error {
	if !s.Enabled() {
		return newSafeError(ErrUnavailable, "audiobookshelf connector is disabled")
	}
	c, err := s.creds.load(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrDecrypt) {
			return newSafeError(ErrDecrypt, "stored credentials could not be decrypted; save a new token")
		}
		return err
	}
	canonicalURL, err := s.client.ValidateBaseURL(c.ServerURL)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultRequestTimeout)
	defer cancel()
	_, err = s.client.FetchMe(probeCtx, canonicalURL, c.Token)
	return err
}

// SyncUser performs a bounded snapshot sync for userID and returns the updated redacted Status.
func (s *Service) SyncUser(ctx context.Context, userID string) (Status, error) {
	return s.syncUser(ctx, userID, false)
}

func (s *Service) syncUser(ctx context.Context, userID string, isBackground bool) (Status, error) {
	if !s.Enabled() {
		return Status{}, newSafeError(ErrUnavailable, "audiobookshelf connector is disabled")
	}
	ul := s.lockForUser(userID)
	if !ul.tryLock() {
		return Status{}, newSafeError(ErrBusy, "audiobookshelf sync already in progress")
	}
	defer ul.unlock()

	syncCtx, cancel := context.WithTimeout(ctx, s.syncTimeout)
	defer cancel()
	if isBackground {
		ul.setBackgroundCancel(cancel)
		defer ul.setBackgroundCancel(nil)
	}
	if errors.Is(syncCtx.Err(), context.Canceled) {
		return Status{}, context.Canceled
	}

	canonicalURL, token, err := s.loadSyncTarget(ctx, syncCtx, userID)
	if err != nil {
		return Status{}, err
	}

	persisted, err := s.syncSnapshot(syncCtx, userID, canonicalURL, token)
	s.notifyWorksSynced(syncCtx, persisted)
	if err != nil {
		err = classifySyncErr(syncCtx, err)
		if !errors.Is(err, context.Canceled) {
			s.persistError(ctx, syncCtx, userID, sanitizeSyncError(err))
		}
		return Status{}, err
	}

	syncedAt := s.now().UTC().Format(time.RFC3339)
	if err := s.creds.RecordSyncSuccess(syncCtx, userID, syncedAt); err != nil {
		return Status{}, classifySyncErr(syncCtx, err)
	}
	st, err := s.creds.GetStatus(syncCtx, userID, s.client.AllowedURLs())
	if err != nil {
		return Status{}, classifySyncErr(syncCtx, err)
	}
	return st, nil
}

func (s *Service) loadSyncTarget(parentCtx, syncCtx context.Context, userID string) (string, string, error) {
	c, err := s.creds.load(syncCtx, userID)
	if err != nil {
		if isSyncCanceled(syncCtx, err) {
			return "", "", context.Canceled
		}
		if errors.Is(err, ErrDecrypt) {
			msg := "stored credentials could not be decrypted; save a new token"
			s.persistError(parentCtx, syncCtx, userID, msg)
			return "", "", newSafeError(ErrDecrypt, msg)
		}
		return "", "", err
	}
	canonicalURL, err := s.client.ValidateBaseURL(c.ServerURL)
	if err != nil {
		s.persistError(parentCtx, syncCtx, userID, "configured server URL is not permitted by ONSHELF_AUDIOBOOKSHELF_URLS")
		return "", "", err
	}
	return canonicalURL, c.Token, nil
}

func (s *Service) persistError(parentCtx, syncCtx context.Context, userID, safeMsg string) {
	if s.isStopping() || errors.Is(parentCtx.Err(), context.Canceled) || errors.Is(syncCtx.Err(), context.Canceled) {
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.creds.RecordSyncError(dbCtx, userID, safeMsg)
}

func (s *Service) notifyWorksSynced(syncCtx context.Context, persisted bool) {
	if !persisted || s.onWorksSynced == nil || s.isStopping() || errors.Is(syncCtx.Err(), context.Canceled) {
		return
	}
	s.onWorksSynced()
}

func (s *Service) syncSnapshot(syncCtx context.Context, userID, canonicalURL, token string) (bool, error) {
	me, err := s.client.FetchMe(syncCtx, canonicalURL, token)
	if err != nil {
		return false, err
	}
	snapshots, err := s.library.ListAudiobookRunSnapshots(syncCtx, userID)
	if err != nil {
		return false, err
	}
	upstreamUserID := strings.TrimSpace(me.ID)
	pending, persisted, err := s.syncExistingRuns(syncCtx, userID, canonicalURL, upstreamUserID, me.MediaProgress, snapshots)
	if err != nil {
		return persisted, err
	}
	newPersisted, err := s.syncUnimportedRuns(syncCtx, userID, canonicalURL, token, upstreamUserID, pending, snapshots)
	return persisted || newPersisted, err
}

func (s *Service) syncExistingRuns(
	syncCtx context.Context,
	userID, canonicalURL, upstreamUserID string,
	entries []ProgressEntry,
	snapshots map[string]library.AudiobookRunSnapshot,
) ([]ProgressEntry, bool, error) {
	pending := make([]ProgressEntry, 0, len(entries))
	persisted := false
	for _, p := range entries {
		if !isEligibleProgress(p) {
			continue
		}
		if err := syncCtx.Err(); err != nil {
			return nil, persisted, err
		}
		sourceKey := DeriveSourceKey(canonicalURL, upstreamUserID, strings.TrimSpace(p.LibraryItemID))
		existing, ok := snapshots[sourceKey]
		if !ok {
			pending = append(pending, p)
			continue
		}
		updated, found, err := s.updateExistingRun(syncCtx, userID, sourceKey, p, existing, snapshots)
		if err != nil {
			return nil, persisted, err
		}
		if !found {
			delete(snapshots, sourceKey)
			pending = append(pending, p)
			continue
		}
		persisted = persisted || updated
	}
	return pending, persisted, nil
}

func (s *Service) updateExistingRun(
	syncCtx context.Context,
	userID, sourceKey string,
	p ProgressEntry,
	existing library.AudiobookRunSnapshot,
	snapshots map[string]library.AudiobookRunSnapshot,
) (bool, bool, error) {
	status, startedAt, finishedAt := progressStatusAndDates(p)
	dur := nextDurationSeconds(existing.DurationSeconds, p.Duration)
	if snapshotMatches(existing, status, startedAt, finishedAt, dur) {
		return false, true, nil
	}
	found, err := s.library.UpdateAudiobookRunProgress(syncCtx, userID, library.AudiobookRunInput{
		SourceKey:       sourceKey,
		Status:          status,
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
		DurationSeconds: dur,
	})
	if err != nil || !found {
		return false, found, err
	}
	snapshots[sourceKey] = library.AudiobookRunSnapshot{
		Status:          status,
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
		DurationSeconds: dur,
	}
	return true, true, nil
}

func (s *Service) syncUnimportedRuns(
	syncCtx context.Context,
	userID, canonicalURL, token, upstreamUserID string,
	pending []ProgressEntry,
	snapshots map[string]library.AudiobookRunSnapshot,
) (bool, error) {
	sort.SliceStable(pending, func(i, j int) bool {
		return progressSortTimestamp(pending[i]) > progressSortTimestamp(pending[j])
	})
	persisted := false
	for _, p := range pending {
		itemID := strings.TrimSpace(p.LibraryItemID)
		sourceKey := DeriveSourceKey(canonicalURL, upstreamUserID, itemID)
		if _, exists := snapshots[sourceKey]; exists {
			continue
		}
		if err := syncCtx.Err(); err != nil {
			return persisted, err
		}
		added, err := s.fetchAndUpsertRun(syncCtx, userID, canonicalURL, token, upstreamUserID, itemID, sourceKey, p, snapshots)
		if err != nil {
			return persisted, err
		}
		persisted = persisted || added
	}
	return persisted, nil
}

func (s *Service) fetchAndUpsertRun(
	syncCtx context.Context,
	userID, canonicalURL, token, upstreamUserID, itemID, sourceKey string,
	p ProgressEntry,
	snapshots map[string]library.AudiobookRunSnapshot,
) (bool, error) {
	item, err := s.client.FetchItem(syncCtx, canonicalURL, token, itemID)
	if err != nil {
		return false, err
	}
	in, ok, err := buildAudiobookRunInput(canonicalURL, upstreamUserID, p, item)
	if err != nil || !ok {
		return false, err
	}
	if err := s.library.UpsertAudiobookRun(syncCtx, userID, in); err != nil {
		return false, err
	}
	snapshots[sourceKey] = library.AudiobookRunSnapshot{
		Status:          in.Status,
		StartedAt:       in.StartedAt,
		FinishedAt:      in.FinishedAt,
		DurationSeconds: in.DurationSeconds,
	}
	return true, nil
}

func isSyncCanceled(syncCtx context.Context, err error) bool {
	return errors.Is(syncCtx.Err(), context.Canceled) || errors.Is(err, context.Canceled)
}

func classifySyncErr(syncCtx context.Context, err error) error {
	if isSyncCanceled(syncCtx, err) {
		return context.Canceled
	}
	if errors.Is(syncCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &UpstreamError{Message: "audiobookshelf sync timed out"}
	}
	return err
}

func progressStatusAndDates(p ProgressEntry) (status, startedAt, finishedAt string) {
	status = "reading"
	startedAt = formatUnixMilliUTC(p.StartedAt)
	if p.IsFinished {
		status = "finished"
		finishedAt = formatUnixMilliUTC(p.FinishedAt)
	}
	return status, startedAt, finishedAt
}

func progressSortTimestamp(p ProgressEntry) int64 {
	var ts int64
	for _, m := range []*unixMilli{p.LastUpdate, p.FinishedAt, p.StartedAt} {
		if m != nil && int64(*m) > ts {
			ts = int64(*m)
		}
	}
	return ts
}

func nextDurationSeconds(existing *int, progressDuration float64) *int {
	if existing != nil {
		return existing
	}
	return roundDurationSeconds(0, progressDuration)
}

func sameDurationSeconds(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func snapshotMatches(existing library.AudiobookRunSnapshot, status, startedAt, finishedAt string, dur *int) bool {
	return existing.Status == status &&
		existing.StartedAt == startedAt &&
		existing.FinishedAt == finishedAt &&
		sameDurationSeconds(existing.DurationSeconds, dur)
}

func isEligibleProgress(p ProgressEntry) bool {
	if strings.TrimSpace(p.LibraryItemID) == "" {
		return false
	}
	if strings.TrimSpace(p.EpisodeID) != "" {
		return false
	}
	if mt := strings.TrimSpace(p.MediaItemType); mt != "" && !strings.EqualFold(mt, "book") {
		return false
	}
	return p.IsFinished || p.Progress > 0 || p.CurrentTime > 0
}

func buildAudiobookRunInput(canonicalURL, upstreamUserID string, p ProgressEntry, item *ItemResponse) (library.AudiobookRunInput, bool, error) {
	if !strings.EqualFold(strings.TrimSpace(item.MediaType), "book") {
		return library.AudiobookRunInput{}, false, nil
	}
	if item.IsEbookOnly(p) {
		return library.AudiobookRunInput{}, false, nil
	}
	title := strings.TrimSpace(item.Media.Metadata.Title)
	if title == "" {
		return library.AudiobookRunInput{}, false, &UpstreamError{Message: "audiobookshelf item response missing title"}
	}
	status, startedAt, finishedAt := progressStatusAndDates(p)
	return library.AudiobookRunInput{
		Title:           title,
		Author:          item.PrimaryAuthor(),
		ISBN:            strings.TrimSpace(item.Media.Metadata.ISBN),
		ASIN:            strings.TrimSpace(item.Media.Metadata.ASIN),
		SourceKey:       DeriveSourceKey(canonicalURL, upstreamUserID, strings.TrimSpace(p.LibraryItemID)),
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
		Status:          status,
		DurationSeconds: roundDurationSeconds(item.Media.Duration, p.Duration),
	}, true, nil
}

func roundDurationSeconds(itemDuration, progressDuration float64) *int {
	dur := itemDuration
	if dur <= 0 {
		dur = progressDuration
	}
	if dur <= 0 {
		return nil
	}
	sec := int(math.Round(dur))
	if sec <= 0 {
		return nil
	}
	return &sec
}

// DeriveSourceKey builds an opaque, deterministic idempotency key from canonical server URL,
// authenticated upstream Audiobookshelf user ID, and library item ID.
func DeriveSourceKey(canonicalServerURL, upstreamUserID, libraryItemID string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%s|%d:%s|%d:%s",
		len(canonicalServerURL), canonicalServerURL,
		len(upstreamUserID), upstreamUserID,
		len(libraryItemID), libraryItemID,
	)
	return "abs_" + hex.EncodeToString(h.Sum(nil))
}

func sanitizeSyncError(err error) string {
	var upErr *UpstreamError
	if errors.As(err, &upErr) && upErr.Message != "" {
		return upErr.Message
	}
	var safeErr *SafeError
	if errors.As(err, &safeErr) && safeErr.Message != "" {
		return safeErr.Message
	}
	if errors.Is(err, ErrDecrypt) {
		return "stored credentials could not be decrypted; save a new token"
	}
	return "audiobookshelf sync failed"
}
