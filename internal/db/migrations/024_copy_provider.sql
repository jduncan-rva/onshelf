-- Optional storefront provider for manual copies. '' is unset; 'kindle' marks a
-- caller-owned Kindle ebook and is valid only on format 'ebook'. Existing rows
-- default to '' so imported, manual and Audiobookshelf copies are unchanged.
ALTER TABLE copies ADD COLUMN provider TEXT NOT NULL DEFAULT ''
    CHECK (provider = '' OR (provider = 'kindle' AND format = 'ebook'));
