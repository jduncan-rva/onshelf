export interface User {
  id: string;
  email: string;
  display_name: string;
  role: 'admin' | 'member';
  created_at: number;
  has_password: boolean;
}

export interface APIKey {
  id: string;
  name: string;
  prefix: string;
  last_used_at?: number;
  created_at: number;
}

export interface AuthorRef { id: string; name: string; role?: string; }

export interface SeriesRef { id: string; name: string; position?: number; position_label?: string; }

export interface WorkSummary {
  id: string;
  title: string;
  sort_title: string;
  description: string;
  first_published_year?: number;
  openlibrary_work_key?: string;
  has_cover: boolean;
  cover_url?: string;
  enrichment_status: string;
  authors: AuthorRef[];
  series: SeriesRef[];
  owned_copies: number;
  owned: boolean;
  owned_formats: string[];
  audiobookshelf_url?: string;
  kindle_url?: string;
  user_status: 'none' | 'tbr' | 'reading' | 'read' | 'dnf';
  user_rating?: number;
  tags: string[];
  index_tags: string[];
  genres: string[];
  primary_isbn?: string;
  page_count?: number;
  duration_seconds?: number;
  last_finished_at?: string;
  read_count: number;
  up_next_position?: number;
  updated_at: number;
}

export interface UpNextResponse {
  works: WorkSummary[];
  total: number;
}

export interface WorksResponse extends UpNextResponse {
  search_mode?: 'lexical' | 'hybrid' | 'degraded';
  search_warning?: string;
  reranked?: boolean;
}

export interface Edition {
  id: string;
  work_id: string;
  isbn10?: string;
  isbn13?: string;
  asin?: string;
  format: string;
  title?: string;
  publisher?: string;
  published_year?: number;
  page_count?: number;
  duration_seconds?: number;
  language?: string;
}

export interface Copy {
  id: string;
  work_id: string;
  edition_id?: string;
  format: string;
  quantity: number;
  owner_user_id?: string;
  lent_to: string;
  notes: string;
  acquired_at: string;
  source: string;
  provider?: 'kindle' | '';
  kindle_asin?: string;
  // Server-generated, read-only link for your copies managed by Audiobookshelf.
  audiobookshelf_url?: string;
}

export interface Impression {
  summary: string;
  moods: string[];
  pace: string | null;
  worked: string[];
  dragged: string[];
  dnf_reason: string | null;
  keep: string | null;
}

export interface LlmSettings {
  enabled: boolean;
  base_url: string;
  model_id: string;
  suppress_reasoning: boolean;
  api_key_set: boolean;
}

export interface UserBook {
  user_id: string;
  work_id: string;
  status: 'none' | 'tbr' | 'reading' | 'read' | 'dnf';
  rating?: number;
  reflection: string;
  impression: Impression | null;
  impression_locked: boolean;
  impression_extraction: { status: string; error: string; updated_at: number } | null;
  impression_overflow: { moods: string[]; pace: string | null } | null;
  tags: string[];
  date_added: string;
}

export interface ReadRun {
  id: string;
  user_id: string;
  work_id: string;
  format: string;
  status: 'reading' | 'finished' | 'dnf';
  started_at: string;
  finished_at: string;
  pages_read?: number;
  duration_seconds?: number;
  source: string;
}

export type ContentWarningStatus = 'has_warnings' | 'verified_none' | 'unreviewed';

export interface ContentWarningAssertion { source_id: string; source_label: string; severity: '' | 'minor' | 'moderate' | 'graphic'; spoiler?: boolean; scope?: string; source_url?: string; source_rev?: string; source_updated_at?: string; ingested_at?: string; note?: string; }

export interface DismissedContentWarning { warning_id: string; label: string; created_at: number; }

export interface ContentWarning { id: string; work_id: string; label: string; domain: string; severity: '' | 'minor' | 'moderate' | 'graphic'; note: string; source: string; source_url: string; warning_id?: string; origin?: 'local' | 'openwarnings'; spoiler?: boolean; sources?: string[]; assertions?: ContentWarningAssertion[]; created_at: number; updated_at: number; }

export interface OpenWarningsIdentifiers {
  isbn13?: string[];
  isbn10?: string[];
  openlibrary_work?: string;
}

export interface OfflineContentWarning { label: string; severity?: ContentWarning['severity']; spoiler?: boolean; }

export interface WorkDetail extends WorkSummary {
  metadata_overrides: string[];
  index_tags_status?: string;
  index_tags_error?: string;
  enrichment_error?: string;
  content_warnings: ContentWarning[];
  content_warning_status?: ContentWarningStatus;
  dismissed_content_warnings?: DismissedContentWarning[];
  openwarnings_contribution_eligible?: boolean;
  editions: Edition[];
  copies: Copy[];
  user_book: UserBook;
  read_runs: ReadRun[];
}

export interface CandidateBook {
  title: string;
  authors: string[];
  description?: string;
  first_published_year?: number;
  openlibrary_work_key?: string;
  hardcover_book_id?: number;
  isbn10?: string;
  isbn13?: string;
  asin?: string;
  format?: string;
  publisher?: string;
  page_count?: number;
  language?: string;
  cover_url?: string;
  series_name?: string;
  series_position?: number;
  genres?: string[];
  source?: string;
}

export interface GenreCount { label: string; count: number; }

export interface MemberSummary {
  user_id: string;
  display_name: string;
  status: 'read' | 'unread';
  owned_formats?: string[];
}

export interface SeriesContext {
  series_id: string;
  name: string;
  position?: number;
  position_label?: string;
  owned_volumes: number;
  fills_gap: boolean;
}

export interface CheckCandidate {
  candidate: CandidateBook;
  matched_by: string;
  verdict: CheckResult['verdict'];
  headline: string;
  work?: WorkDetail;
  household_activity?: MemberSummary[];
  series_context?: SeriesContext;
  content_warnings?: ContentWarning[];
  content_warning_status?: ContentWarningStatus;
}

export type LookupInputKind = 'isbn' | 'asin' | 'kindle_link' | 'kindle_share' | 'short_link' | 'text';

export interface CheckResult {
  query: string;
  matched_by: string;
  asin?: string;
  input_kind?: LookupInputKind;
  input_notice?: string;
  verdict: 'owned_unread' | 'owned_reading' | 'owned_read' | 'not_owned_tbr' | 'not_owned_read' | 'not_in_library';
  headline: string;
  household_activity?: MemberSummary[];
  series_context?: SeriesContext;
  content_warnings?: ContentWarning[];
  content_warning_status?: ContentWarningStatus;
  work?: WorkDetail;
  matches?: WorkSummary[];
  candidate?: CandidateBook;
  candidates?: CheckCandidate[];
  lookup_error?: string;
}

export interface AuthorListItem {
  id: string;
  name: string;
  total_works: number;
  owned_works: number;
  read_works: number;
  has_photo: boolean;
  photo_url?: string;
  short_description?: string;
}

export interface AuthorDetail extends AuthorListItem {
  bio?: string;
  birth_date?: string;
  death_date?: string;
  wikipedia_url?: string;
  website_url?: string;
  enrichment_status: 'pending' | 'complete' | 'failed';
  average_rating?: number;
  owned_copies: number;
  works: WorkSummary[];
  series: SeriesDetail[];
}

export interface SeriesEntry {
  work: WorkSummary;
  position?: number;
  position_label?: string;
}

export interface SeriesVolume { position: number; title: string; authors: string[]; isbn: string; cover_url?: string; first_published_year?: number; trailing: boolean; }

export interface SeriesDetail {
  id: string;
  name: string;
  total_books: number;
  owned_books: number;
  read_books: number;
  missing_positions: number[];
  missing_volumes?: SeriesVolume[];
  bibliography_status?: 'pending' | 'ready' | 'empty' | 'failed';
  entries: SeriesEntry[];
}

export interface ReadingGoal {
  year: string;
  books?: number;
  pages?: number;
  listening_hours?: number;
}

/** A label with a count, as returned by the stats API. */
export interface LabelCount { label: string; count: number; }

/** Label counts for the selected year and for all time. */
export interface ScopedLabelCounts { year: LabelCount[]; all_time: LabelCount[]; }

export type ImpressionFilterKey = 'mood' | 'pace' | 'worked' | 'dragged' | 'dnf_reason' | 'keep';

export type ShelfOwnership = 'all' | 'owned' | 'not_owned';
export type ShelfReadingState = 'all' | 'unread' | 'tbr' | 'up_next' | 'reading' | 'read' | 'dnf';
export type ShelfFormatFilter = 'all' | 'physical' | 'ebook' | 'audiobook';
export type ShelfProviderFilter = 'all' | 'kindle';
export type ShelfSort = '' | 'updated' | 'added' | 'title' | 'author' | 'rating' | 'finished' | 'year';
export type ShelfLengthBucket = '' | 'short' | 'medium' | 'long';
export type ShelfRatedFilter = '' | 'true' | 'false';

export interface ShelfFilters extends ImpressionFilters {
  q: string;
  title: string;
  author_name: string;
  ownership: ShelfOwnership;
  reading_state: ShelfReadingState;
  format: ShelfFormatFilter;
  provider: ShelfProviderFilter;
  sort: ShelfSort;
  genre: string[];
  author: string;
  tag: string[];
  series: string;
  length: ShelfLengthBucket;
  min_pages: string;
  max_pages: string;
  min_duration_minutes: string;
  max_duration_minutes: string;
  min_rating: string;
  max_rating: string;
  rated: ShelfRatedFilter;
}

export interface ImpressionFilters {
  mood: string;
  pace: string;
  worked: string;
  dragged: string;
  dnf_reason: string;
  keep: string;
}

export type ImpressionFacetsResponse = Record<ImpressionFilterKey, LabelCount[]>;

export interface FormatRating {
  label: string;
  average: number;
  count: number;
}

export interface ScopedFormatRatings {
  year: FormatRating[];
  all_time: FormatRating[];
}

export interface ImpressionRating {
  label: string;
  count: number;
  average_rating: number | null;
}

export interface ScopedImpressionRatings {
  year: ImpressionRating[];
  all_time: ImpressionRating[];
}

export interface StatsResponse {
  year: string;
  available_years: string[];
  goal?: ReadingGoal;
  summary: {
    listening_seconds_this_year: number;
    listening_seconds_total: number;
    total_works: number;
    owned_works: number;
    owned_copies: number;
    owned_unread: number;
    unowned_tbr: number;
    tbr_count: number;
    reading_count: number;
    read_works: number;
    read_runs_total: number;
    read_this_year: number;
    pages_this_year: number;
    average_rating?: number;
    total_authors: number;
    total_series: number;
  };
  mood_breakdown: ScopedImpressionRatings;
  pace_breakdown: ScopedImpressionRatings;
  worked_breakdown: ScopedImpressionRatings;
  dragged_breakdown: ScopedImpressionRatings;
  dnf_reason_breakdown: ScopedLabelCounts & { current_works: { label: string; count: number }[] };
  dnf_summary: {
    year: number;
    all_time: number;
    current_works: number;
  };
  books_by_month: { month: string; books: number; pages: number; added: number }[];
  books_by_year: { year: string; books: number; pages: number; listening_seconds: number }[];
  length_distribution: ScopedLabelCounts;
  genre_breakdown: ScopedLabelCounts;
  tag_breakdown: ScopedLabelCounts;
  format_breakdown: { label: string; count: number }[];
  rating_distribution: { label: string; count: number }[];
  rating_by_format: ScopedFormatRatings;
  recent_runs: {
    run_id: string;
    work_id: string;
    title: string;
    authors: string;
    has_cover: boolean;
    cover_url?: string;
    format: string;
    status: string;
    started_at: string;
    finished_at: string;
    pages_read?: number;
    source: string;
  }[];
}

export interface ImportSummary {
  rows_processed: number;
  works_created: number;
  works_updated: number;
  copies_added: number;
  read_runs_added: number;
  skipped: number;
  errors?: string[];
}

export interface AudiobookshelfStatus {
  linked: boolean;
  server_url: string;
  allowed_server_urls: string[];
  last_sync_at: string | null;
  last_error: string;
}

export interface OfflineWork {
  id: string;
  title: string;
  authors: AuthorRef[];
  series: SeriesRef[];
  owned_copies: number;
  // Optional on pre-upgrade cached snapshots; always emitted by current servers.
  owned_formats?: string[];
  audiobookshelf_url?: string;
  content_warnings?: OfflineContentWarning[];
  content_warning_status?: ContentWarningStatus;
  user_status: 'none' | 'tbr' | 'reading' | 'read' | 'dnf';
  isbn10s: string[];
  isbn13s: string[];
  // Optional on pre-upgrade cached snapshots; always emitted by current servers.
  asins?: string[];
  verdict: CheckResult['verdict'];
  headline: string;
}

/** GET /api/v1/offline-snapshot; times are Unix milliseconds. */
export interface OfflineSnapshot { user_id: string; session_expires_at: number; synced_at: number; works: OfflineWork[]; }

export interface OfflineMatch { query: string; kind: 'isbn' | 'asin' | 'short_link' | 'text'; matches: OfflineWork[]; asin?: string; notice?: string; }

export interface ShellStatus { state: 'pending' | 'ready' | 'disabled' | 'unsupported' | 'failed'; detail: string; }

export interface SearchLink {
  label: string;
  url_template: string;
  copy_isbn?: boolean;
  owned_only?: boolean;
}

export interface MissingVolumeSelection { seriesId?: string; seriesName: string; position: number; title: string; author: string; isbn: string; query: string; coverUrl?: string; firstPublishedYear?: number; trailing?: boolean; }
export interface AddBookPrefill { seriesName: string; seriesPosition: number; title?: string; author?: string; isbn?: string; }

export interface IsbnImportSummary {
  added: number;
  matched: number;
  invalid: string[];
  errors?: string[];
}

export interface ProviderSettings {
  enabled: boolean;
  base_url: string;
  model_id: string;
  api_key_set: boolean;
}

export type DiscoverStatus = 'ready' | 'pending' | 'insufficient_history' | 'unavailable';

export interface DiscoverCandidate {
  id: string;
  title: string;
  authors: string[];
  openlibrary_work_key?: string;
  isbn10?: string;
  isbn13?: string;
  cover_url?: string;
  first_published_year?: number;
  reason: string;
}

export interface DiscoverRailResponse {
  status: DiscoverStatus;
  generated_at: number | null;
  candidates: DiscoverCandidate[];
}

export interface HouseholdVersion { version: string; commit: string; build_time: string; }

export interface HouseholdVersionCheck { tag: string; url: string; update_available: boolean; }
