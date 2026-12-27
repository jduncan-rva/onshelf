package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
)

type checkBookArgs struct {
	Q string `json:"q" jsonschema:"ISBN-10/ISBN-13 (hyphens allowed), Kindle ASIN, Amazon/Kindle URL, Kindle share snippet, or free-text title/author"`
}

type searchLibraryArgs struct {
	Mood         string     `json:"mood,omitempty" jsonschema:"your current impression mood (canonical StoryGraph mood)"`
	Pace         string     `json:"pace,omitempty" jsonschema:"your current impression pace: slow, medium, fast"`
	Worked       string     `json:"worked,omitempty" jsonschema:"your current worked facet: writing, characters, plot, pacing, atmosphere, ending, ideas, narration"`
	Dragged      string     `json:"dragged,omitempty" jsonschema:"your current dragged facet (same values as worked)"`
	DNFReason    string     `json:"dnf_reason,omitempty" jsonschema:"your current DNF reason: wrong_time, pacing, writing, characters, narration, lost_interest, content"`
	Keep         string     `json:"keep,omitempty" jsonschema:"your current keep disposition: reread, one_and_done, unhaul"`
	Q            string     `json:"q,omitempty" jsonschema:"full-text title/author/series/genres/index_tags/description/personal-tag query, an exact ISBN, or an exact Kindle/Audible ASIN"`
	Ownership    string     `json:"ownership,omitempty" jsonschema:"restrict by caller ownership: all, owned, or not_owned (default all)"`
	ReadingState string     `json:"reading_state,omitempty" jsonschema:"restrict by your reading state: all, unread (none/missing or tbr), tbr, up_next (your queue), reading, read, or dnf (default all)"`
	Filter       string     `json:"filter,omitempty" jsonschema:"legacy filter alias; non-default values cannot be combined with non-default ownership or reading_state"`
	Format       string     `json:"format,omitempty" jsonschema:"restrict by caller copy format: all, physical (hardcover or paperback), ebook, or audiobook (default all); intersects ownership"`
	Provider     string     `json:"provider,omitempty" jsonschema:"restrict by caller copy provider: all or kindle (default all); intersects ownership"`
	AuthorID     string     `json:"author_id,omitempty" jsonschema:"only works by this author ID"`
	SeriesID     string     `json:"series_id,omitempty" jsonschema:"only works in this series ID"`
	Title        string     `json:"title,omitempty" jsonschema:"case-insensitive substring of the work title"`
	Author       string     `json:"author,omitempty" jsonschema:"case-insensitive substring of any credited author name"`
	Tag          stringList `json:"tag,omitempty" jsonschema:"tag or tags (AND): each must be a catalog index tag or a personal tag of yours, ignoring case and surrounding spaces"`
	Genre        stringList `json:"genre,omitempty" jsonschema:"genre or genres (OR) from the shared catalog, ignoring case and surrounding spaces"`
	Length       string     `json:"length,omitempty" jsonschema:"length bucket: short (<300 pages or <8h), medium (300-499 pages or 8h to <15h), long (500+ pages or 15h+); matches pages or duration unless format physical or ebook (pages) or audiobook (duration) selects the unit; unknown lengths never match"`
	MinPages     *int       `json:"min_pages,omitempty" jsonschema:"inclusive minimum canonical page count (non-negative)"`
	MaxPages     *int       `json:"max_pages,omitempty" jsonschema:"inclusive maximum canonical page count (non-negative)"`
	MinDuration  *int       `json:"min_duration_minutes,omitempty" jsonschema:"inclusive minimum canonical audio duration in minutes (non-negative)"`
	MaxDuration  *int       `json:"max_duration_minutes,omitempty" jsonschema:"inclusive maximum canonical audio duration in minutes (non-negative)"`
	MinRating    *float64   `json:"min_rating,omitempty" jsonschema:"inclusive minimum of your rating, 0.25 to 5 in quarter steps"`
	MaxRating    *float64   `json:"max_rating,omitempty" jsonschema:"inclusive maximum of your rating, 0.25 to 5 in quarter steps"`
	Rated        *bool      `json:"rated,omitempty" jsonschema:"true: only works you rated; false: only works you have not rated (cannot combine with rating bounds)"`
	Sort         string     `json:"sort,omitempty" jsonschema:"result order; added sorts your date added newest first, unknown dates last, then sort title and ID; omitted means queue order for reading_state/filter up_next, relevance for a text query, else updated"`
	Limit        int        `json:"limit,omitempty" jsonschema:"page size (default 200, max 500)"`
	Offset       int        `json:"offset,omitempty" jsonschema:"number of results to skip"`
}

type workIDArgs struct {
	WorkID string `json:"work_id" jsonschema:"OnShelf work ID (from check_book or search_library)"`
}

type readingStatusArgs struct {
	WorkID        string              `json:"work_id" jsonschema:"existing OnShelf work ID"`
	Status        string              `json:"status" jsonschema:"your reading status for the work"`
	Rating        *float64            `json:"rating,omitempty" jsonschema:"your rating, 0.25 to 5 in quarter steps; omit to keep current"`
	Reflection    *string             `json:"reflection,omitempty" jsonschema:"your personal reflection; omit to keep current"`
	Impression    *library.Impression `json:"impression,omitempty" jsonschema:"manual structured impression; locks against automatic changes"`
	LogCompletion bool                `json:"log_completion,omitempty" jsonschema:"only with status read or dnf: also log one manual outcome run dated today (finished for read, dnf for dnf) if you have no matching run for the work yet, dated or undated (never logs a reread); omit or false to change status only"`
}

type copyArgs struct {
	WorkID     string `json:"work_id" jsonschema:"existing OnShelf work ID"`
	EditionID  string `json:"edition_id,omitempty" jsonschema:"edition ID from get_work editions (must be an ebook edition of the work when provider is kindle)"`
	Format     string `json:"format,omitempty" jsonschema:"hardcover, paperback, ebook, audiobook, ... (default paperback; defaults to ebook when provider is kindle)"`
	Provider   string `json:"provider,omitempty" jsonschema:"optional copy provider: empty or kindle (valid only on ebook copies)"`
	KindleASIN string `json:"kindle_asin,omitempty" jsonschema:"optional Kindle ASIN (10 chars [0-9A-Z], leading B, at least one digit); valid only when provider is kindle; binds the copy to an ebook edition of the work"`
	Quantity   int    `json:"quantity,omitempty" jsonschema:"number of copies (default 1)"`
	LentTo     string `json:"lent_to,omitempty" jsonschema:"who currently borrows it"`
	Notes      string `json:"notes,omitempty" jsonschema:"private copy notes"`
	AcquiredAt string `json:"acquired_at,omitempty" jsonschema:"acquisition date YYYY-MM-DD"`
}

type leaveTBRArgs struct {
	WorkID string                  `json:"work_id" jsonschema:"existing OnShelf work ID currently on your TBR"`
	Copies []library.ConfirmedCopy `json:"copies" jsonschema:"exactly your current manual hardcover/paperback copies of the work as {id, format, quantity} from get_work; empty array when you own none"`
}

type readRunArgs struct {
	WorkID          string `json:"work_id" jsonschema:"existing OnShelf work ID"`
	Status          string `json:"status,omitempty" jsonschema:"run status (default finished); finished sets your work status to read, reading sets it to reading"`
	EditionID       string `json:"edition_id,omitempty" jsonschema:"edition ID from get_work editions (must belong to work_id)"`
	Format          string `json:"format,omitempty" jsonschema:"format read, e.g. ebook or audiobook"`
	StartedAt       string `json:"started_at,omitempty" jsonschema:"start date YYYY-MM-DD"`
	FinishedAt      string `json:"finished_at,omitempty" jsonschema:"finish date YYYY-MM-DD"`
	PagesRead       *int   `json:"pages_read,omitempty" jsonschema:"pages read"`
	DurationSeconds *int   `json:"duration_seconds,omitempty" jsonschema:"listening time in seconds"`
}

type contentWarningIDArgs struct {
	ID string `json:"id" jsonschema:"existing content warning ID"`
}

type addContentWarningArgs struct {
	WorkID         string `json:"work_id" jsonschema:"existing OnShelf work ID"`
	Label          string `json:"label" jsonschema:"warning label (required, max 80 characters)"`
	Severity       string `json:"severity,omitempty" jsonschema:"optional severity: minor, moderate, or graphic (empty for unset)"`
	Note           string `json:"note,omitempty" jsonschema:"optional brief context note (max 500 characters)"`
	SourceURL      string `json:"source_url,omitempty" jsonschema:"optional http or https reference URL"`
	OpenWarningsID string `json:"openwarnings_id,omitempty" jsonschema:"optional OpenWarnings warning ID to override (clears any matching dismissal)"`
}

type dismissContentWarningArgs struct {
	WorkID    string `json:"work_id" jsonschema:"existing OnShelf work ID"`
	WarningID string `json:"warning_id" jsonschema:"OpenWarnings warning ID to dismiss"`
	Label     string `json:"label,omitempty" jsonschema:"optional warning label stored for display under Dismissed"`
}

type restoreContentWarningArgs struct {
	WorkID    string `json:"work_id" jsonschema:"existing OnShelf work ID"`
	WarningID string `json:"warning_id" jsonschema:"dismissed OpenWarnings warning ID to restore"`
}

type updateContentWarningArgs struct {
	ID        string `json:"id" jsonschema:"existing content warning ID"`
	Label     string `json:"label" jsonschema:"warning label (required, max 80 characters)"`
	Severity  string `json:"severity,omitempty" jsonschema:"severity: minor, moderate, or graphic (empty for unset)"`
	Note      string `json:"note,omitempty" jsonschema:"brief context note (max 500 characters)"`
	SourceURL string `json:"source_url,omitempty" jsonschema:"optional http or https reference URL"`
}

// mcpToolScopes explicitly classifies every registered MCP tool as read or
// write. Unknown tools fail closed to auth.ScopeWrite so a newly registered
// tool cannot silently default to onshelf:read.
var mcpToolScopes = map[string]string{
	"check_book":                       auth.ScopeRead,
	"search_library":                   auth.ScopeRead,
	"get_impression_stats":             auth.ScopeRead,
	"get_work":                         auth.ScopeRead,
	"get_up_next":                      auth.ScopeRead,
	"list_content_warnings_vocabulary": auth.ScopeRead,
	"set_reading_status":               auth.ScopeWrite,
	"mark_copy_owned":                  auth.ScopeWrite,
	"leave_tbr":                        auth.ScopeWrite,
	"log_read_run":                     auth.ScopeWrite,
	"add_to_up_next":                   auth.ScopeWrite,
	"remove_from_up_next":              auth.ScopeWrite,
	"reorder_up_next":                  auth.ScopeWrite,
	"add_content_warning":              auth.ScopeWrite,
	"update_content_warning":           auth.ScopeWrite,
	"remove_content_warning":           auth.ScopeWrite,
	"dismiss_content_warning":          auth.ScopeWrite,
	"restore_content_warning":          auth.ScopeWrite,
}

// mcpToolScope is the OIDC scope a tools/call needs.
func mcpToolScope(tool string) string {
	if mcpToolScopes[tool] == auth.ScopeRead {
		return auth.ScopeRead
	}
	return auth.ScopeWrite
}

// requireMCPToolScope backs the HTTP-level insufficient_scope check with the
// tool name the SDK actually dispatches.
func requireMCPToolScope(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok {
			if g, scope := accessTokenGrant(ctx), mcpToolScope(call.Params.Name); g != nil && !g.Allows(scope) {
				return nil, fmt.Errorf("insufficient_scope: %s requires %s", call.Params.Name, scope)
			}
		}
		return next(ctx, method, req)
	}
}

func (s *Server) registerMCPTools(srv *mcp.Server) {
	srv.AddReceivingMiddleware(requireMCPToolScope)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "check_book",
		Description: "Bookstore verdict for an ISBN, Kindle ASIN, Amazon/Kindle URL, Kindle share snippet, or title/author: whether you own it (with owned_formats, optional read-only audiobookshelf_url and kindle_url, and format-aware headline) and whether you have read it. Also matches family-owned works, returning only other actual owners’ names, formats and read/unread status; links do not grant Audiobookshelf or Amazon access. Amazon/Kindle URLs and share snippets are parsed locally and never fetched; bare short links (like a.co) return input_kind short_link with input_notice and zero outbound calls. ASIN inputs check the local catalog first (matched_by asin); on a local miss with metadata enabled, resolves via ASIN-capable providers and falls back to any extracted URL title slug or share text while preserving asin on the result and candidates. Text queries rank local matches by relevance with a typo fallback; on a local miss with metadata enabled, returns ordered upstream candidates each with its own verdict (the first is the top-level verdict). Top-level verdicts and every candidate include merged content_warnings (local + read-time OpenWarnings dataset overlay) and content_warning_status (has_warnings, verified_none, or unreviewed; unreviewed never means safe). series_context reports other caller-owned volumes and whether this book fills a gap.",
		InputSchema: mcpSchema[checkBookArgs](nil),
	}, s.mcpCheckBook)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search_library",
		Description: "Search caller-owned works and works you personally track with independent ownership (all, owned, not_owned) and reading_state (all, unread, tbr, up_next, reading, read, dnf) filters; Wishlist is ownership=not_owned with reading_state=tbr (matching Stats summary.unowned_tbr) and Owned & Unread is ownership=owned with reading_state=unread (matching summary.owned_unread). Legacy filter values remain supported as aliases, but non-default filter values cannot be combined with non-default ownership or reading_state. Owned copy format (all, physical, ebook, or audiobook) and provider (all or kindle) intersect ownership. Text queries search title, authors, series, ISBNs, genres, LLM-indexed subject tags, synopsis/description, and your personal tags, ranking by relevance (with a conservative typo fallback) unless sort is given; exact ISBN and ASIN queries match editions directly without calling embeddings or the reranker. When the household enables embeddings, free-text queries (never empty, ISBN, or ASIN queries) also fuse semantic similarity over catalog text within the same filtered set, so related works match without shared keywords; when the household enables the reranker, relevance-ranked free-text queries (no explicit sort, never empty, ISBN, ASIN, or up_next queue order) also rescore the top 40 results by cross-encoder relevance over shared catalog text, keeping exact titles first and the same set and total; omitted sort with reading_state/filter up_next keeps queue order. Returns {works, total, search_mode, search_warning?, reranked}: search_mode is lexical, hybrid, or degraded (embedding provider failed, so keyword results only, and/or reranker failed, so pre-rerank order; with a human-readable search_warning); reranked reports whether the reranker reordered the results. Works carry owned_formats, index_tags, and optional read-only audiobookshelf_url and kindle_url; links do not grant Audiobookshelf or Amazon access, and status and rating fields are yours only. Optional mood, pace, worked, dragged, dnf_reason and keep filter only your current canonical impression. Structured filters: title and author (case-insensitive substrings), genre (string or array, OR), tag (string or array, AND; catalog index tags or your personal tags), length (short/medium/long on canonical pages or audio duration; format physical or ebook selects pages and audiobook selects duration; unknown lengths never match), inclusive min/max_pages and min/max_duration_minutes, and your own min/max_rating (quarter steps) and rated. Every supplied filter intersects all others; invalid or contradictory values fail. Summaries expose canonical page_count and duration_seconds. Omit or leave empty to disable.",
		InputSchema: mcpSearchLibrarySchema(),
	}, s.mcpSearchLibrary)

	mcp.AddTool(srv, &mcp.Tool{Name: "get_impression_stats", Description: "Your current impression labels attributed to your finished runs, selected year and all time, with mean current rating over distinct rated works; DNF reason counts distinguish logged attempts from currently DNF works.", InputSchema: mcpSchema[impressionStatsArgs](nil)}, s.mcpImpressionStats)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_work",
		Description: "Full details for a caller-owned or personally tracked work: editions, your copies, owned_formats, catalog genres and LLM-indexed subject tags (index_tags), optional read-only audiobookshelf_url and kindle_url (links do not grant Audiobookshelf or Amazon access), merged content_warnings (local + read-time OpenWarnings dataset overlay), content_warning_status (has_warnings, verified_none, or unreviewed), dismissed_content_warnings, and your own reading state, reflection, impression (including read-only legacy overflow), and read runs.",
		InputSchema: mcpSchema[workIDArgs](nil),
	}, s.mcpGetWork)
	srv.AddReceivingMiddleware(rejectLegacyReadingFields)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_reading_status",
		Description: "Set your reading status on an existing work (creates your personal entry if needed). Omitted rating/reflection/impression keep their current values. A supplied impression object replaces the entire impression and locks it; legacy overflow is read-only. Status changes alone never create read history; deleting or editing away your last finished or dnf run returns a matching read or dnf status to TBR if you own a hardcover or paperback copy, otherwise to none; pass log_completion=true with status read or dnf to also record today's finished or dnf run when you have no matching run for the work (removes the work from Up Next).",
		InputSchema: mcpSchema[readingStatusArgs](map[string][]any{"status": {"tbr", "reading", "read", "dnf"}}),
	}, s.mcpSetReadingStatus)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "mark_copy_owned",
		Description: "Add a caller-owned copy of an existing work, owned by you. Additive: each call adds another copy record. Pass provider=\"kindle\" (ebook only, defaults format to ebook) and optional kindle_asin (10 chars [0-9A-Z], leading B, at least one digit) to bind a Kindle copy to an ebook edition of the work. A hardcover, paperback, or Kindle ebook copy also puts your unset (missing or none) status on TBR; tbr, reading, read, and dnf are kept, and non-Kindle ebook or audiobook copies never change status. Returns the copy.",
		InputSchema: mcpSchema[copyArgs](map[string][]any{"provider": {"", "kindle"}}),
	}, s.mcpMarkCopyOwned)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "leave_tbr",
		Description: "Take a work off your TBR (for a print book you gave away, sold or donated). Atomically deletes exactly the confirmed caller-owned manual hardcover/paperback copies and clears your status; Kindle copies, other ebooks, Audiobookshelf-managed audiobooks, ownerless and other members' copies are kept. If you then own no copies and have no runs, rating, reflection, impression or tags, your empty entry and Up Next membership are removed so the work leaves your Shelf and Wishlist. Fails with a conflict and changes nothing when the work is no longer on your TBR or copies does not match your current print copies. Returns {visible} telling whether the work remains in your Shelf. Use set_reading_status for ordinary transitions; they never remove copies.",
		InputSchema: mcpSchema[leaveTBRArgs](nil),
	}, s.mcpLeaveTBR)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "log_read_run",
		Description: "Log one of your read-throughs of an existing work. A non-empty edition_id must belong to work_id.",
		InputSchema: mcpSchema[readRunArgs](map[string][]any{"status": {"reading", "finished", "dnf"}}),
	}, s.mcpLogReadRun)
	mcp.AddTool(srv, &mcp.Tool{Name: "get_up_next", Description: "Get your ordered reading queue.", InputSchema: mcpSchema[struct{}](nil)}, s.mcpGetUpNext)
	mcp.AddTool(srv, &mcp.Tool{Name: "add_to_up_next", Description: "Append or move a visible work to a one-based queue position.", InputSchema: mcpSchema[addUpNextArgs](nil)}, s.mcpAddUpNext)
	mcp.AddTool(srv, &mcp.Tool{Name: "remove_from_up_next", Description: "Remove a work from your reading queue.", InputSchema: mcpSchema[workIDArgs](nil)}, s.mcpRemoveUpNext)
	mcp.AddTool(srv, &mcp.Tool{Name: "reorder_up_next", Description: "Replace your queue order with every currently queued work ID exactly once.", InputSchema: mcpSchema[reorderUpNextArgs](nil)}, s.mcpReorderUpNext)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_content_warnings_vocabulary",
		Description: "Return the active canonical OpenWarnings content warning vocabulary and counts of warning labels present on works visible to you.",
		InputSchema: mcpSchema[struct{}](nil),
	}, s.mcpListContentWarningsVocabulary)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "add_content_warning",
		Description: "Attach a manual shared content warning to a work visible to you. Pass openwarnings_id to override a dataset warning (clears any matching dismissal). Rejects duplicate labels or duplicate openwarnings_id on the same work. An empty warnings list means verified_none only when content_warning_status is verified_none; otherwise it is unreviewed and never means safe.",
		InputSchema: mcpSchema[addContentWarningArgs](map[string][]any{"severity": {"", "minor", "moderate", "graphic"}}),
	}, s.mcpAddContentWarning)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "update_content_warning",
		Description: "Replace all editable fields (label, severity, note, source_url) of a content warning on a work visible to you, mark its source as manual, and preserve any existing openwarnings_id override link.",
		InputSchema: mcpSchema[updateContentWarningArgs](map[string][]any{"severity": {"", "minor", "moderate", "graphic"}}),
	}, s.mcpUpdateContentWarning)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "remove_content_warning",
		Description: "Remove a content warning from a work visible to you. If it overrides an OpenWarnings warning ID, a dismissal is recorded atomically so the dataset warning does not reappear.",
		InputSchema: mcpSchema[contentWarningIDArgs](nil),
	}, s.mcpRemoveContentWarning)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "dismiss_content_warning",
		Description: "Idempotently suppress an OpenWarnings dataset warning ID on a work visible to you. Dismissals persist across dataset refreshes.",
		InputSchema: mcpSchema[dismissContentWarningArgs](nil),
	}, s.mcpDismissContentWarning)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "restore_content_warning",
		Description: "Remove a local dismissal for an OpenWarnings warning ID on a work visible to you.",
		InputSchema: mcpSchema[restoreContentWarningArgs](nil),
	}, s.mcpRestoreContentWarning)

}

func rejectLegacyReadingFields(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok && call.Params.Name == "set_reading_status" {
			var args map[string]json.RawMessage
			if err := json.Unmarshal(call.Params.Arguments, &args); err == nil {
				for _, field := range []string{"review", "private_notes", "moods", "pace"} {
					if _, exists := args[field]; exists {
						result := &mcp.CallToolResult{}
						result.SetError(fmt.Errorf("removed field %s; use reflection and impression", field))
						return result, nil
					}
				}
			}
		}
		return next(ctx, method, req)
	}
}

// mcpSchema infers the input schema for T and restricts the named properties to enums.
func mcpSchema[T any](enums map[string][]any) *jsonschema.Schema {
	sch, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("mcp schema %T: %v", *new(T), err))
	}
	for name, vals := range enums {
		sch.Properties[name].Enum = vals
	}
	return sch
}

func mcpUserID(ctx context.Context) (string, error) {
	u, ok := auth.UserFromContext(ctx)
	if !ok {
		return "", auth.ErrUnauthorized
	}
	return u.ID, nil
}

func requireWorkID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("work_id is required")
	}
	return id, nil
}

func toolErr(op string, err error) error {
	if errors.Is(err, library.ErrNotFound) {
		return fmt.Errorf("%s: work not found", op)
	}
	if errors.Is(err, library.ErrWorkLimit) {
		return library.ErrWorkLimit
	}
	if errors.Is(err, library.ErrInvalidInput) || errors.Is(err, library.ErrConflict) {
		return fmt.Errorf("%s: %w", op, err)
	}
	log.Printf("mcp %s: internal error: %v", op, err)
	return fmt.Errorf("%s: %s", op, internalErrMsg)
}

func (s *Server) mcpCheckBook(ctx context.Context, _ *mcp.CallToolRequest, in checkBookArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	var res library.Resolver
	if s.cfg.Resolver != nil && s.cfg.Resolver.Enabled() {
		res = s.cfg.Resolver
	}
	out, err := s.cfg.Library.CheckBook(ctx, uid, in.Q, res)
	if err != nil {
		return nil, nil, toolErr("check_book", err)
	}
	return nil, out, nil
}

func (s *Server) mcpSearchLibrary(ctx context.Context, _ *mcp.CallToolRequest, in searchLibraryArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	if in.Limit < 0 || in.Offset < 0 {
		return nil, nil, errors.New("search_library: limit and offset must be non-negative")
	}
	res, err := s.cfg.Library.SearchWorks(ctx, uid, library.ListFilter{
		Mood: in.Mood, Pace: in.Pace, Worked: in.Worked, Dragged: in.Dragged, DNFReason: in.DNFReason, Keep: in.Keep,
		Query: in.Q, Filter: in.Filter, Ownership: in.Ownership, ReadingState: in.ReadingState, Format: in.Format, Provider: in.Provider,
		AuthorID: in.AuthorID, SeriesID: in.SeriesID, Sort: in.Sort, Limit: in.Limit, Offset: in.Offset,
		Title: in.Title, Author: in.Author, Genres: in.Genre, Tags: in.Tag, Length: in.Length,
		MinPages: in.MinPages, MaxPages: in.MaxPages, MinDurationMinutes: in.MinDuration, MaxDurationMinutes: in.MaxDuration,
		MinRating: in.MinRating, MaxRating: in.MaxRating, Rated: in.Rated,
	}, s.search)
	if err != nil {
		return nil, nil, toolErr("search_library", err)
	}
	return nil, res, nil
}

func (s *Server) mcpGetWork(ctx context.Context, _ *mcp.CallToolRequest, in workIDArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	d, err := s.cfg.Library.GetWork(ctx, uid, id)
	if err != nil {
		return nil, nil, toolErr("get_work", err)
	}
	return nil, d, nil
}

func (s *Server) mcpSetReadingStatus(ctx context.Context, _ *mcp.CallToolRequest, in readingStatusArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	ub, err := s.cfg.Library.UpsertUserState(ctx, uid, id, library.UserStateInput{
		Status: &in.Status, Rating: in.Rating, Reflection: in.Reflection, Impression: in.Impression,
		LogCompletion: in.LogCompletion,
	})
	if err != nil {
		return nil, nil, toolErr("set_reading_status", err)
	}
	s.wakeExtraction(ctx, ub)
	return nil, ub, nil
}

func (s *Server) mcpMarkCopyOwned(ctx context.Context, _ *mcp.CallToolRequest, in copyArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.cfg.Library.AddCopy(ctx, uid, id, library.CopyInput{
		EditionID: in.EditionID, Format: in.Format, Quantity: in.Quantity,
		LentTo: in.LentTo, Notes: in.Notes, AcquiredAt: in.AcquiredAt,
		Provider: in.Provider, KindleASIN: in.KindleASIN,
	})
	if err != nil {
		return nil, nil, toolErr("mark_copy_owned", err)
	}
	return nil, c, nil
}

func (s *Server) mcpLeaveTBR(ctx context.Context, _ *mcp.CallToolRequest, in leaveTBRArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	visible, err := s.cfg.Library.LeaveTBR(ctx, uid, id, in.Copies)
	if err != nil {
		return nil, nil, toolErr("leave_tbr", err)
	}
	return nil, map[string]bool{"visible": visible}, nil
}

func (s *Server) mcpLogReadRun(ctx context.Context, _ *mcp.CallToolRequest, in readRunArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	run, err := s.cfg.Library.AddReadRun(ctx, uid, id, library.ReadRunInput{
		EditionID: in.EditionID, Format: in.Format, Status: in.Status, StartedAt: in.StartedAt,
		FinishedAt: in.FinishedAt, PagesRead: in.PagesRead, DurationSeconds: in.DurationSeconds,
	})
	if err != nil {
		return nil, nil, toolErr("log_read_run", err)
	}
	return nil, run, nil
}

func (s *Server) mcpGetUpNext(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	out, err := s.getUpNext(ctx, uid)
	if err != nil {
		return nil, nil, toolErr("get_up_next", err)
	}
	return nil, out, nil
}
func (s *Server) mcpAddUpNext(ctx context.Context, _ *mcp.CallToolRequest, in addUpNextArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.cfg.Library.AddToUpNext(ctx, uid, in.WorkID, in.Position); err != nil {
		return nil, nil, toolErr("add_to_up_next", err)
	}
	return s.mcpGetUpNext(ctx, nil, struct{}{})
}
func (s *Server) mcpRemoveUpNext(ctx context.Context, _ *mcp.CallToolRequest, in workIDArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.cfg.Library.RemoveFromUpNext(ctx, uid, in.WorkID); err != nil {
		return nil, nil, toolErr("remove_from_up_next", err)
	}
	return s.mcpGetUpNext(ctx, nil, struct{}{})
}
func (s *Server) mcpReorderUpNext(ctx context.Context, _ *mcp.CallToolRequest, in reorderUpNextArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.cfg.Library.ReorderUpNext(ctx, uid, in.WorkIDs); err != nil {
		return nil, nil, toolErr("reorder_up_next", err)
	}
	return s.mcpGetUpNext(ctx, nil, struct{}{})
}

func (s *Server) mcpListContentWarningsVocabulary(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	vocab, err := s.cfg.Library.ContentWarningVocabulary(ctx, uid)
	if err != nil {
		return nil, nil, toolErr("list_content_warnings_vocabulary", err)
	}
	return nil, vocab, nil
}

func (s *Server) mcpAddContentWarning(ctx context.Context, _ *mcp.CallToolRequest, in addContentWarningArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	workID, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	cw, err := s.cfg.Library.AddContentWarning(ctx, uid, workID, library.ContentWarningInput{
		Label: in.Label, Severity: in.Severity, Note: in.Note, SourceURL: in.SourceURL, OpenWarningsID: in.OpenWarningsID,
	})
	if err != nil {
		return nil, nil, toolErr("add_content_warning", err)
	}
	return nil, cw, nil
}

func (s *Server) mcpUpdateContentWarning(ctx context.Context, _ *mcp.CallToolRequest, in updateContentWarningArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return nil, nil, errors.New("id is required")
	}
	cw, err := s.cfg.Library.UpdateContentWarning(ctx, uid, id, library.ContentWarningInput{
		Label: in.Label, Severity: in.Severity, Note: in.Note, SourceURL: in.SourceURL,
	})
	if errors.Is(err, library.ErrNotFound) {
		return nil, nil, errors.New("update_content_warning: content warning not found")
	}
	if err != nil {
		return nil, nil, toolErr("update_content_warning", err)
	}
	return nil, cw, nil
}

func (s *Server) mcpRemoveContentWarning(ctx context.Context, _ *mcp.CallToolRequest, in contentWarningIDArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return nil, nil, errors.New("id is required")
	}
	err = s.cfg.Library.DeleteContentWarning(ctx, uid, id)
	if errors.Is(err, library.ErrNotFound) {
		return nil, nil, errors.New("remove_content_warning: content warning not found")
	}
	if err != nil {
		return nil, nil, toolErr("remove_content_warning", err)
	}
	return nil, map[string]bool{"deleted": true}, nil
}

func (s *Server) mcpDismissContentWarning(ctx context.Context, _ *mcp.CallToolRequest, in dismissContentWarningArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	workID, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	d, err := s.cfg.Library.DismissContentWarning(ctx, uid, workID, in.WarningID, in.Label)
	if err != nil {
		return nil, nil, toolErr("dismiss_content_warning", err)
	}
	return nil, d, nil
}

func (s *Server) mcpRestoreContentWarning(ctx context.Context, _ *mcp.CallToolRequest, in restoreContentWarningArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	workID, err := requireWorkID(in.WorkID)
	if err != nil {
		return nil, nil, err
	}
	err = s.cfg.Library.RestoreContentWarning(ctx, uid, workID, in.WarningID)
	if errors.Is(err, library.ErrNotFound) {
		return nil, nil, errors.New("restore_content_warning: dismissal or work not found")
	}
	if err != nil {
		return nil, nil, toolErr("restore_content_warning", err)
	}
	return nil, map[string]bool{"restored": true}, nil
}

type impressionStatsArgs struct {
	Year string `json:"year,omitempty" jsonschema:"four-digit calendar year; defaults to current year"`
}

func (s *Server) mcpImpressionStats(ctx context.Context, _ *mcp.CallToolRequest, in impressionStatsArgs) (*mcp.CallToolResult, any, error) {
	uid, err := mcpUserID(ctx)
	if err != nil {
		return nil, nil, err
	}
	out, err := s.cfg.Library.ImpressionStats(ctx, uid, in.Year)
	if err != nil {
		return nil, nil, toolErr("get_impression_stats", err)
	}
	return nil, out, nil
}

func mcpSearchLibrarySchema() *jsonschema.Schema {
	enums := map[string][]any{
		"ownership":     {"all", "owned", "not_owned"},
		"reading_state": {"all", "unread", "tbr", "up_next", "reading", "read", "dnf"},
		"filter":        {"all", "owned", "owned_unread", "unowned_tbr", "tbr", "reading", "read", "dnf", "up_next"},
		"format":        {"all", "physical", "ebook", "audiobook"},
		"provider":      {"all", "kindle"},
		"sort":          {"updated", "title", "year", "author", "rating", "finished", "added", "up_next"},
		"length":        {"", "short", "medium", "long"},
	}
	for name, values := range library.ImpressionFilterOptions() {
		enums[name] = []any{""}
		for _, value := range values {
			enums[name] = append(enums[name], value)
		}
	}
	sch := mcpSchema[searchLibraryArgs](enums)
	for _, name := range []string{"genre", "tag"} {
		p := sch.Properties[name]
		p.Type, p.Types = "", []string{"string", "array"}
		p.Items = &jsonschema.Schema{Type: "string"}
	}
	return sch
}

// stringList accepts a single JSON string or an array of strings, keeping
// single-value genre/tag arguments compatible.
type stringList []string

func (l *stringList) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*l = stringList{one}
		return nil
	}
	return json.Unmarshal(data, (*[]string)(l))
}
