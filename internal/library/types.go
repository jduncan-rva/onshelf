package library

// WorkSummary is returned in cover walls, search results, series strips, and check cards.
type WorkSummary struct {
	ID                 string      `json:"id"`
	Title              string      `json:"title"`
	SortTitle          string      `json:"sort_title"`
	Description        string      `json:"description"`
	FirstPublishedYear *int        `json:"first_published_year,omitempty"`
	OpenLibraryWorkKey string      `json:"openlibrary_work_key,omitempty"`
	HardcoverBookID    *int        `json:"hardcover_book_id,omitempty"`
	HasCover           bool        `json:"has_cover"`
	CoverURL           string      `json:"cover_url,omitempty"`
	EnrichmentStatus   string      `json:"enrichment_status"`
	Authors            []AuthorRef `json:"authors"`
	Series             []SeriesRef `json:"series"`
	OwnedCopies        int         `json:"owned_copies"`
	Owned              bool        `json:"owned"`
	OwnedFormats       []string    `json:"owned_formats"`
	AudiobookshelfURL  string      `json:"audiobookshelf_url,omitempty"`
	KindleURL          string      `json:"kindle_url,omitempty"`
	UserStatus         string      `json:"user_status"`
	UserRating         *float64    `json:"user_rating,omitempty"`
	Tags               []string    `json:"tags"`
	IndexTags          []string    `json:"index_tags"`
	Genres             []string    `json:"genres"`
	PrimaryISBN        string      `json:"primary_isbn,omitempty"`
	PageCount          *int        `json:"page_count,omitempty"`
	DurationSeconds    *int        `json:"duration_seconds,omitempty"`
	LastFinishedAt     string      `json:"last_finished_at,omitempty"`
	UpNextPosition     *int        `json:"up_next_position,omitempty"`
	ReadCount          int         `json:"read_count"`
	UpdatedAt          int64       `json:"updated_at"`
}

type WorkDetail struct {
	WorkSummary
	MetadataOverrides                []string                  `json:"metadata_overrides"`
	IndexTagsStatus                  string                    `json:"index_tags_status,omitempty"`
	IndexTagsError                   string                    `json:"index_tags_error,omitempty"`
	EnrichmentError                  string                    `json:"enrichment_error,omitempty"`
	Editions                         []Edition                 `json:"editions"`
	Copies                           []Copy                    `json:"copies"`
	UserBook                         UserBook                  `json:"user_book"`
	ReadRuns                         []ReadRun                 `json:"read_runs"`
	ContentWarnings                  []ContentWarning          `json:"content_warnings"`
	ContentWarningStatus             string                    `json:"content_warning_status"`
	DismissedContentWarnings         []DismissedContentWarning `json:"dismissed_content_warnings"`
	OpenWarningsContributionEligible bool                      `json:"openwarnings_contribution_eligible,omitempty"`
}

const (
	ContentWarningOriginLocal        = "local"
	ContentWarningOriginOpenWarnings = "openwarnings"

	ContentWarningStatusHasWarnings  = "has_warnings"
	ContentWarningStatusVerifiedNone = "verified_none"
	ContentWarningStatusUnreviewed   = "unreviewed"
)

// ContentWarningAssertion is one source-attributed assertion backing an OpenWarnings warning.
type ContentWarningAssertion struct {
	SourceID        string `json:"source_id"`
	SourceLabel     string `json:"source_label"`
	Severity        string `json:"severity,omitempty"`
	Spoiler         bool   `json:"spoiler,omitempty"`
	Scope           string `json:"scope,omitempty"`
	SourceURL       string `json:"source_url,omitempty"`
	SourceRev       string `json:"source_rev,omitempty"`
	SourceUpdatedAt string `json:"source_updated_at,omitempty"`
	IngestedAt      string `json:"ingested_at,omitempty"`
	Note            string `json:"note,omitempty"`
}

// DismissedContentWarning records a local suppression of an OpenWarnings warning ID on a work.
type DismissedContentWarning struct {
	WarningID string `json:"warning_id"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"created_at"`
}

// OfflineContentWarning is the compact warning projection included in offline snapshots.
type OfflineContentWarning struct {
	WarningID string `json:"warning_id,omitempty"`
	Label     string `json:"label"`
	Domain    string `json:"domain"`
	Severity  string `json:"severity"`
	Spoiler   bool   `json:"spoiler,omitempty"`
	Origin    string `json:"origin"`
}

// ContentWarning is a local or read-time OpenWarnings warning attached to a work.
type ContentWarning struct {
	ID         string                    `json:"id"`
	WorkID     string                    `json:"work_id"`
	WarningID  string                    `json:"warning_id,omitempty"`
	Label      string                    `json:"label"`
	Domain     string                    `json:"domain"`
	Severity   string                    `json:"severity"`
	Note       string                    `json:"note"`
	Source     string                    `json:"source"`
	SourceURL  string                    `json:"source_url"`
	Origin     string                    `json:"origin"`
	Spoiler    bool                      `json:"spoiler,omitempty"`
	Sources    []string                  `json:"sources,omitempty"`
	Assertions []ContentWarningAssertion `json:"assertions,omitempty"`
	CreatedAt  int64                     `json:"created_at"`
	UpdatedAt  int64                     `json:"updated_at"`
}

type AuthorRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
}

type SeriesRef struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Position      *float64 `json:"position,omitempty"`
	PositionLabel string   `json:"position_label,omitempty"`
}

type Edition struct {
	ID              string `json:"id"`
	WorkID          string `json:"work_id"`
	ISBN10          string `json:"isbn10,omitempty"`
	ISBN13          string `json:"isbn13,omitempty"`
	ASIN            string `json:"asin,omitempty"`
	Format          string `json:"format"`
	Title           string `json:"title,omitempty"`
	Publisher       string `json:"publisher,omitempty"`
	PublishedYear   *int   `json:"published_year,omitempty"`
	PageCount       *int   `json:"page_count,omitempty"`
	DurationSeconds *int   `json:"duration_seconds,omitempty"`
	Language        string `json:"language,omitempty"`
}

type Copy struct {
	ID                string `json:"id"`
	WorkID            string `json:"work_id"`
	EditionID         string `json:"edition_id,omitempty"`
	Format            string `json:"format"`
	Quantity          int    `json:"quantity"`
	OwnerUserID       string `json:"owner_user_id,omitempty"`
	LentTo            string `json:"lent_to"`
	Notes             string `json:"notes"`
	AcquiredAt        string `json:"acquired_at"`
	Source            string `json:"source"`
	AudiobookshelfURL string `json:"audiobookshelf_url,omitempty"`
	Provider          string `json:"provider,omitempty"`    // "" or "kindle" (ebook copies only)
	KindleASIN        string `json:"kindle_asin,omitempty"` // ASIN of the linked ebook edition of a Kindle copy
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
}

type UserBook struct {
	UserID             string              `json:"user_id"`
	WorkID             string              `json:"work_id"`
	Status             string              `json:"status"`
	Rating             *float64            `json:"rating,omitempty"`
	Reflection         string              `json:"reflection"`
	Tags               []string            `json:"tags"`
	Impression         *Impression         `json:"impression"`
	ImpressionLocked   bool                `json:"impression_locked"`
	ImpressionOverflow *ImpressionOverflow `json:"impression_overflow"`
	// ImpressionExtraction is the caller's redacted LLM extraction state; nil when never queued.
	ImpressionExtraction *ImpressionExtraction `json:"impression_extraction"`
	DateAdded            string                `json:"date_added"`
	UpdatedAt            int64                 `json:"updated_at"`
}

type ReadRun struct {
	ID              string `json:"id"`
	UserID          string `json:"user_id"`
	WorkID          string `json:"work_id"`
	EditionID       string `json:"edition_id,omitempty"`
	Format          string `json:"format"`
	Status          string `json:"status"`
	StartedAt       string `json:"started_at"`
	FinishedAt      string `json:"finished_at"`
	PagesRead       *int   `json:"pages_read,omitempty"`
	DurationSeconds *int   `json:"duration_seconds,omitempty"`
	Source          string `json:"source"`
	SourceKey       string `json:"source_key,omitempty"`
	CreatedAt       int64  `json:"created_at"`
}

type MemberSummary struct {
	OwnedFormats []string `json:"owned_formats"`
	UserID       string   `json:"user_id"`
	DisplayName  string   `json:"display_name"`
	Status       string   `json:"status"`
}

type CandidateBook struct {
	Title              string   `json:"title"`
	Authors            []string `json:"authors"`
	Description        string   `json:"description,omitempty"`
	FirstPublishedYear *int     `json:"first_published_year,omitempty"`
	OpenLibraryWorkKey string   `json:"openlibrary_work_key,omitempty"`
	HardcoverBookID    *int     `json:"hardcover_book_id,omitempty"`
	ISBN10             string   `json:"isbn10,omitempty"`
	ISBN13             string   `json:"isbn13,omitempty"`
	ASIN               string   `json:"asin,omitempty"`
	Format             string   `json:"format,omitempty"`
	Publisher          string   `json:"publisher,omitempty"`
	PageCount          *int     `json:"page_count,omitempty"`
	Language           string   `json:"language,omitempty"`
	CoverURL           string   `json:"cover_url,omitempty"`
	SeriesName         string   `json:"series_name,omitempty"`
	SeriesPosition     *float64 `json:"series_position,omitempty"`
	Genres             []string `json:"genres,omitempty"`
	Source             string   `json:"source,omitempty"`
}

// CheckVerdict is the Work-level bookstore verdict for one resolved book. Work
// is set only when the book matches a work visible to the caller.
type CheckVerdict struct {
	MatchedBy            string           `json:"matched_by"`
	Verdict              string           `json:"verdict"`
	Headline             string           `json:"headline"`
	Work                 *WorkDetail      `json:"work,omitempty"`
	HouseholdActivity    []MemberSummary  `json:"household_activity,omitempty"`
	SeriesContext        *SeriesContext   `json:"series_context,omitempty"`
	ContentWarnings      []ContentWarning `json:"content_warnings"`
	ContentWarningStatus string           `json:"content_warning_status"`
}

// CheckCandidate is one selectable upstream catalog result with its own verdict.
type CheckCandidate struct {
	Candidate CandidateBook `json:"candidate"`
	CheckVerdict
}

// SeriesContext summarizes caller ownership of the other volumes in the
// checked book's series. FillsGap is true only for an unowned integer
// position (1-1000) below the highest owned integer position that no other
// owned volume occupies.
type SeriesContext struct {
	SeriesID      string   `json:"series_id"`
	Name          string   `json:"name"`
	Position      *float64 `json:"position,omitempty"`
	PositionLabel string   `json:"position_label,omitempty"`
	OwnedVolumes  int      `json:"owned_volumes"`
	FillsGap      bool     `json:"fills_gap"`
}

// CheckResult's top-level verdict describes the initial choice: the local
// match, or the first upstream candidate when Candidates is set.
type CheckResult struct {
	Query       string `json:"query"`
	ASIN        string `json:"asin,omitempty"`
	InputKind   string `json:"input_kind,omitempty"`
	InputNotice string `json:"input_notice,omitempty"`
	CheckVerdict
	Matches     []WorkSummary    `json:"matches,omitempty"`
	Candidate   *CandidateBook   `json:"candidate,omitempty"`
	Candidates  []CheckCandidate `json:"candidates,omitempty"`
	LookupError string           `json:"lookup_error,omitempty"`
}

type AuthorListItem struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	TotalWorks       int    `json:"total_works"`
	OwnedWorks       int    `json:"owned_works"`
	ReadWorks        int    `json:"read_works"`
	HasPhoto         bool   `json:"has_photo"`
	PhotoURL         string `json:"photo_url,omitempty"`
	ShortDescription string `json:"short_description,omitempty"`
}

type AuthorDetail struct {
	AuthorListItem
	Bio              string         `json:"bio,omitempty"`
	BirthDate        string         `json:"birth_date,omitempty"`
	DeathDate        string         `json:"death_date,omitempty"`
	WikipediaURL     string         `json:"wikipedia_url,omitempty"`
	WebsiteURL       string         `json:"website_url,omitempty"`
	EnrichmentStatus string         `json:"enrichment_status"`
	AverageRating    *float64       `json:"average_rating,omitempty"`
	OwnedCopies      int            `json:"owned_copies"`
	Works            []WorkSummary  `json:"works"`
	Series           []SeriesDetail `json:"series"`
}

// CandidateAuthor is an upstream author profile gathered by metadata providers.
type CandidateAuthor struct {
	Name                 string `json:"name,omitempty"`
	OpenLibraryAuthorKey string `json:"openlibrary_author_key,omitempty"`
	Bio                  string `json:"bio,omitempty"`
	ShortDescription     string `json:"short_description,omitempty"`
	BirthDate            string `json:"birth_date,omitempty"`
	DeathDate            string `json:"death_date,omitempty"`
	PhotoURL             string `json:"photo_url,omitempty"`
	WikidataID           string `json:"wikidata_id,omitempty"`
	WikipediaURL         string `json:"wikipedia_url,omitempty"`
	WebsiteURL           string `json:"website_url,omitempty"`
	Source               string `json:"source,omitempty"`
}

// PendingAuthor holds the minimal author snapshot needed by the metadata enricher.
type PendingAuthor struct {
	ID                   string
	Name                 string
	OpenLibraryAuthorKey string
	WikidataID           string
	HasPhoto             bool
}

type SeriesEntry struct {
	Work          WorkSummary `json:"work"`
	Position      *float64    `json:"position,omitempty"`
	PositionLabel string      `json:"position_label,omitempty"`
}

// MissingSeriesVolume is an enriched main-line volume missing from the caller's visible series entries.
type MissingSeriesVolume struct {
	Position           int      `json:"position"`
	Title              string   `json:"title"`
	Authors            []string `json:"authors"`
	ISBN               string   `json:"isbn"`
	CoverURL           string   `json:"cover_url,omitempty"`
	FirstPublishedYear *int     `json:"first_published_year,omitempty"`
	Trailing           bool     `json:"trailing"`
}

type SeriesDetail struct {
	ID                 string                `json:"id"`
	Name               string                `json:"name"`
	BibliographyStatus string                `json:"bibliography_status"`
	TotalBooks         int                   `json:"total_books"`
	OwnedBooks         int                   `json:"owned_books"`
	ReadBooks          int                   `json:"read_books"`
	MissingPositions   []int                 `json:"missing_positions"`
	MissingVolumes     []MissingSeriesVolume `json:"missing_volumes"`
	Entries            []SeriesEntry         `json:"entries"`
}

type ListFilter struct {
	family             bool // Bookstore Check only
	Mood               string
	Pace               string
	Worked             string
	Dragged            string
	DNFReason          string
	Keep               string
	Query              string
	Filter             string // legacy: all, owned, owned_unread, unowned_tbr, tbr, reading, read, dnf, up_next
	Ownership          string // all, owned, not_owned
	ReadingState       string // all, unread, tbr, up_next, reading, read, dnf
	Format             string // all, physical, ebook, audiobook
	Provider           string // all, kindle
	AuthorID           string
	SeriesID           string
	Title              string   // case-insensitive substring of the work title
	Author             string   // case-insensitive substring of any credited author name
	Genres             []string // OR: any shared catalog genre, case-insensitive
	Tags               []string // AND: each an index tag or the caller's personal tag
	Length             string   // short, medium, long (pages or duration unless Format selects the unit)
	MinPages           *int     // inclusive canonical page bounds
	MaxPages           *int
	MinDurationMinutes *int // inclusive canonical duration bounds
	MaxDurationMinutes *int
	MinRating          *float64 // inclusive caller rating bounds, 0.25–5 quarter steps
	MaxRating          *float64
	Rated              *bool  // caller has (true) or lacks (false) a rating
	Sort               string // updated, title, author, rating, finished, added, year, up_next
	Limit              int
	Offset             int
}

type StatsSummary struct {
	ListeningSecondsTotal    int      `json:"listening_seconds_total"`
	ListeningSecondsThisYear int      `json:"listening_seconds_this_year"`
	TotalWorks               int      `json:"total_works"`
	OwnedWorks               int      `json:"owned_works"`
	OwnedCopies              int      `json:"owned_copies"`
	OwnedUnread              int      `json:"owned_unread"`
	UnownedTBR               int      `json:"unowned_tbr"`
	TBRCount                 int      `json:"tbr_count"`
	ReadingCount             int      `json:"reading_count"`
	ReadWorks                int      `json:"read_works"`
	ReadRunsTotal            int      `json:"read_runs_total"`
	ReadThisYear             int      `json:"read_this_year"`
	PagesThisYear            int      `json:"pages_this_year"`
	AverageRating            *float64 `json:"average_rating,omitempty"`
	TotalAuthors             int      `json:"total_authors"`
	TotalSeries              int      `json:"total_series"`
}

type MonthBucket struct {
	Month string `json:"month"` // YYYY-MM
	Books int    `json:"books"`
	Pages int    `json:"pages"`
	Added int    `json:"added"`
}

type YearBucket struct {
	ListeningSeconds int    `json:"listening_seconds"`
	Year             string `json:"year"`
	Books            int    `json:"books"`
	Pages            int    `json:"pages"`
}

type LabelCount struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

type RecentRun struct {
	RunID      string `json:"run_id"`
	WorkID     string `json:"work_id"`
	Title      string `json:"title"`
	Authors    string `json:"authors"`
	HasCover   bool   `json:"has_cover"`
	CoverURL   string `json:"cover_url,omitempty"`
	Format     string `json:"format"`
	Status     string `json:"status"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	PagesRead  *int   `json:"pages_read,omitempty"`
	Source     string `json:"source"`
}

type StatsResponse struct {
	ImpressionBreakdowns
	Goal               *ReadingGoal        `json:"goal,omitempty"`
	Year               string              `json:"year"`
	Summary            StatsSummary        `json:"summary"`
	BooksByMonth       []MonthBucket       `json:"books_by_month"`
	AvailableYears     []string            `json:"available_years"`
	BooksByYear        []YearBucket        `json:"books_by_year"`
	FormatBreakdown    []LabelCount        `json:"format_breakdown"`
	RatingDistribution []LabelCount        `json:"rating_distribution"`
	LengthDistribution ScopedCounts        `json:"length_distribution"`
	GenreBreakdown     ScopedCounts        `json:"genre_breakdown"`
	TagBreakdown       ScopedCounts        `json:"tag_breakdown"`
	RatingByFormat     ScopedFormatRatings `json:"rating_by_format"`
	RecentRuns         []RecentRun         `json:"recent_runs"`
	DNFSummary         DNFSummary          `json:"dnf_summary"`
}

// DNFSummary counts the caller's logged did-not-finish runs (selected year by finish month, and all time)
// separately from works whose current status is dnf.
type DNFSummary struct {
	Year         int `json:"year"`
	AllTime      int `json:"all_time"`
	CurrentWorks int `json:"current_works"`
}

// ScopedCounts holds label counts for the selected year and for all time; arrays are never nil.
type ScopedCounts struct {
	Year    []LabelCount `json:"year"`
	AllTime []LabelCount `json:"all_time"`
}

// FormatRating is the average current rating of distinct rated works finished in one format.
type FormatRating struct {
	Label   string  `json:"label"`
	Average float64 `json:"average"`
	Count   int     `json:"count"`
}

// ScopedFormatRatings holds format ratings for the selected year and all time; arrays are never nil.
type ScopedFormatRatings struct {
	Year    []FormatRating `json:"year"`
	AllTime []FormatRating `json:"all_time"`
}
