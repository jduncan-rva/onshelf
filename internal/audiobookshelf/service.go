package audiobookshelf

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

const (
	DefaultPollInterval = 15 * time.Minute
	DefaultSyncTimeout  = 2 * time.Minute
)

// Config configures the per-user Audiobookshelf connector service.
type Config struct {
	DB             *sql.DB
	Library        *library.Store
	MasterKey      *secretkey.MasterKey
	FamilyID       string // empty selects the fixture family namespace
	AllowedURLsEnv string
	HTTPClient     *http.Client
	PollInterval   time.Duration
	SyncTimeout    time.Duration
	Now            func() time.Time
	OnWorksSynced  func()
	AuditLogger    *slog.Logger // nil writes JSON audit records to stderr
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
	familyID      string
	audit         *slog.Logger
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
	allowed, err := ParseAllowedURLs(cfg.AllowedURLsEnv)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(allowed, cfg.HTTPClient)
	if err != nil {
		return nil, err
	}
	familyID := cfg.FamilyID
	if familyID == "" {
		familyID = FixtureFamilyID
	}
	creds, err := NewFamilyCredentialStore(cfg.DB, familyID, cfg.MasterKey)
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

	auditLogger := cfg.AuditLogger
	if auditLogger == nil {
		auditLogger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}

	return &Service{
		creds:         creds,
		familyID:      familyID,
		audit:         auditLogger,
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

// RunOnce executes a single poll pass across all linked users.
func (s *Service) RunOnce(ctx context.Context) {
	s.PollAll(ctx)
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
	if _, err := s.syncUser(ctx, userID, true); err != nil && !isExpectedBackgroundErr(err) {
		log.Printf("audiobookshelf: background sync failed for user %s: %s", userID, sanitizeSyncError(err))
	}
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
	if err := s.creds.RecordSyncError(dbCtx, userID, safeMsg); err != nil {
		s.audit.ErrorContext(dbCtx, "audit", "event", "sync_status_persist", "outcome", "failed", "user_id", userID, "error", err.Error())
	}
}

func (s *Service) notifyWorksSynced(syncCtx context.Context, persisted bool) {
	if !persisted || s.onWorksSynced == nil || s.isStopping() || errors.Is(syncCtx.Err(), context.Canceled) {
		return
	}
	s.onWorksSynced()
}

func (s *Service) syncSnapshot(syncCtx context.Context, userID, canonicalURL, token string) (bool, error) {
	progressPersisted, progressLimited, progressErr := s.syncProgress(syncCtx, userID, canonicalURL, token)
	if isSyncCanceled(syncCtx, progressErr) || syncCtx.Err() != nil {
		if progressErr != nil {
			return progressPersisted, progressErr
		}
		return progressPersisted, syncCtx.Err()
	}
	inventoryChanged, inventoryErr := s.syncInventory(syncCtx, userID, canonicalURL, token)
	inventoryLimited := errors.Is(inventoryErr, library.ErrWorkLimit)
	if inventoryLimited {
		inventoryErr = nil
	}
	persisted := progressPersisted || inventoryChanged
	progressErr, inventoryErr = s.applyWorkLimit(syncCtx, progressLimited, inventoryLimited, progressErr, inventoryErr)
	if progressErr != nil && inventoryErr != nil {
		return persisted, combineSyncErrors(progressErr, inventoryErr)
	}
	if progressErr != nil {
		return persisted, progressErr
	}
	return persisted, inventoryErr
}

// applyWorkLimit audits a denied sync once and folds the denial into the phase
// errors. When no other phase failed, a single cap error is reported.
func (s *Service) applyWorkLimit(ctx context.Context, progressLimited, inventoryLimited bool, progressErr, inventoryErr error) (error, error) {
	if !progressLimited && !inventoryLimited {
		return progressErr, inventoryErr
	}
	s.audit.InfoContext(ctx, "audit", "event", "family_limit", "outcome", "denied",
		"limit", "works", "max", s.library.MaxWorks(), "family_id", s.familyID)
	if progressErr == nil && inventoryErr == nil {
		return &limitedSyncError{}, nil
	}
	if progressLimited {
		progressErr = &limitedSyncError{cause: progressErr}
	}
	if inventoryLimited {
		inventoryErr = &limitedSyncError{cause: inventoryErr}
	}
	return progressErr, inventoryErr
}

type combinedSyncError struct {
	err error
}

func (e *combinedSyncError) Error() string { return e.err.Error() }
func (e *combinedSyncError) Unwrap() error { return e.err }

func combineSyncErrors(progressErr, inventoryErr error) error {
	if errors.Is(progressErr, context.Canceled) || errors.Is(inventoryErr, context.Canceled) {
		return context.Canceled
	}
	msg := formatPhaseSyncError("progress sync", progressErr) + "; " + formatPhaseSyncError("inventory sync", inventoryErr)
	var upErr *UpstreamError
	var base error = &SafeError{Message: msg}
	if errors.As(progressErr, &upErr) || errors.As(inventoryErr, &upErr) ||
		errors.Is(progressErr, context.DeadlineExceeded) || errors.Is(inventoryErr, context.DeadlineExceeded) {
		base = &UpstreamError{Message: msg}
	}
	return &combinedSyncError{err: base}
}

func promoteCombinedTimeout(syncCtx context.Context, combined *combinedSyncError) error {
	if !errors.Is(syncCtx.Err(), context.DeadlineExceeded) {
		return combined
	}
	msg := combined.Error()
	var upErr *UpstreamError
	if errors.As(combined, &upErr) && strings.Contains(msg, "timed out") {
		return combined
	}
	if !strings.Contains(msg, "timed out") {
		msg += "; audiobookshelf sync timed out"
	}
	return &combinedSyncError{err: &UpstreamError{Message: msg}}
}

func (s *Service) syncProgress(syncCtx context.Context, userID, canonicalURL, token string) (persisted, limited bool, err error) {
	me, err := s.client.FetchMe(syncCtx, canonicalURL, token)
	if err != nil {
		return false, false, err
	}
	snapshots, err := s.library.ListAudiobookRunSnapshots(syncCtx, userID)
	if err != nil {
		return false, false, err
	}
	upstreamUserID := strings.TrimSpace(me.ID)
	deduped := dedupeEligibleProgress(canonicalURL, upstreamUserID, me.MediaProgress)
	pending, persisted, err := s.syncExistingRuns(syncCtx, userID, deduped, snapshots)
	if err != nil {
		return persisted, false, err
	}
	newPersisted, limited, err := s.syncUnimportedRuns(syncCtx, userID, canonicalURL, token, upstreamUserID, pending)
	return persisted || newPersisted, limited, err
}

func (s *Service) syncInventory(syncCtx context.Context, userID, canonicalURL, token string) (bool, error) {
	items, err := s.client.FetchInventory(syncCtx, canonicalURL, token)
	if err != nil {
		return false, err
	}
	return s.library.ReconcileAudiobookInventory(syncCtx, userID, canonicalURL, items)
}

func (s *Service) syncExistingRuns(
	syncCtx context.Context,
	userID string,
	entries []keyedProgress,
	snapshots map[string]library.AudiobookRunSnapshot,
) ([]keyedProgress, bool, error) {
	pending := make([]keyedProgress, 0, len(entries))
	persisted := false
	for _, kp := range entries {
		if err := syncCtx.Err(); err != nil {
			return nil, persisted, err
		}
		existing, ok := snapshots[kp.sourceKey]
		if !ok {
			pending = append(pending, kp)
			continue
		}
		updated, found, err := s.updateExistingRun(syncCtx, userID, kp.sourceKey, kp.entry, existing)
		if err != nil {
			return nil, persisted, err
		}
		if !found {
			pending = append(pending, kp)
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
	return true, true, nil
}

func (s *Service) syncUnimportedRuns(
	syncCtx context.Context,
	userID, canonicalURL, token, upstreamUserID string,
	pending []keyedProgress,
) (persisted, limited bool, err error) {
	sort.SliceStable(pending, func(i, j int) bool {
		return progressSortTimestamp(pending[i].entry) > progressSortTimestamp(pending[j].entry)
	})
	for _, kp := range pending {
		if err := syncCtx.Err(); err != nil {
			return persisted, limited, err
		}
		itemID := strings.TrimSpace(kp.entry.LibraryItemID)
		added, err := s.fetchAndUpsertRun(syncCtx, userID, canonicalURL, token, upstreamUserID, itemID, kp.entry)
		if errors.Is(err, library.ErrWorkLimit) {
			limited = true
			continue
		}
		if err != nil {
			return persisted, limited, err
		}
		persisted = persisted || added
	}
	return persisted, limited, nil
}

func (s *Service) fetchAndUpsertRun(
	syncCtx context.Context,
	userID, canonicalURL, token, upstreamUserID, itemID string,
	p ProgressEntry,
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
	return true, nil
}

func isSyncCanceled(syncCtx context.Context, err error) bool {
	return errors.Is(syncCtx.Err(), context.Canceled) || errors.Is(err, context.Canceled)
}

func classifySyncErr(syncCtx context.Context, err error) error {
	if isSyncCanceled(syncCtx, err) {
		return context.Canceled
	}
	var combined *combinedSyncError
	if errors.As(err, &combined) {
		return promoteCombinedTimeout(syncCtx, combined)
	}
	if errors.Is(syncCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &UpstreamError{Message: "audiobookshelf sync timed out"}
	}
	return err
}

// limitedSyncError reports that new works were skipped at the family work
// limit, optionally alongside another safe failure from the same phase.
type limitedSyncError struct{ cause error }

func (e *limitedSyncError) Error() string {
	if e.cause == nil {
		return library.ErrWorkLimit.Error()
	}
	return library.ErrWorkLimit.Error() + "; " + sanitizeSyncError(e.cause)
}

func (e *limitedSyncError) Unwrap() []error {
	if e.cause == nil {
		return []error{library.ErrWorkLimit}
	}
	return []error{library.ErrWorkLimit, e.cause}
}
