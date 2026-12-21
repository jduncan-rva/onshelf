-- Track provider-managed Audiobookshelf household copies with a unique canonical
-- item URL identity and per-connection observation claims so overlapping accounts
-- share one managed copy and pruning happens atomically on last claim removal,
-- disconnect, user deletion, or server change.

ALTER TABLE copies ADD COLUMN audiobookshelf_url TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_copies_audiobookshelf_url ON copies(audiobookshelf_url) WHERE audiobookshelf_url != '';

CREATE TABLE audiobookshelf_copy_observations (
    user_id TEXT NOT NULL REFERENCES audiobookshelf_connections(user_id) ON DELETE CASCADE,
    copy_id TEXT NOT NULL REFERENCES copies(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, copy_id)
);
CREATE INDEX idx_abs_observations_copy ON audiobookshelf_copy_observations(copy_id);

CREATE TRIGGER audiobookshelf_copy_observations_ad
AFTER DELETE ON audiobookshelf_copy_observations
BEGIN
    DELETE FROM copies
    WHERE id = OLD.copy_id
      AND audiobookshelf_url != ''
      AND NOT EXISTS (
          SELECT 1 FROM audiobookshelf_copy_observations WHERE copy_id = OLD.copy_id
      );
END;

CREATE TRIGGER audiobookshelf_connections_server_au
AFTER UPDATE OF server_url ON audiobookshelf_connections
WHEN OLD.server_url != NEW.server_url
BEGIN
    DELETE FROM audiobookshelf_copy_observations WHERE user_id = OLD.user_id;
END;
