-- Schema 23. Schema 22 belongs to the reading-token scopes change, which
-- merges first; every statement here is safe to run whether or not 22 ran.

-- The Saved and Skipped shelves start from the member's own marks instead
-- of walking every story by date.
CREATE INDEX IF NOT EXISTS states_saved ON states(user_id,entry_id) WHERE saved=1;
CREATE INDEX IF NOT EXISTS states_skipped ON states(user_id,entry_id) WHERE skipped=1;

-- Polite fetching adds feeds columns through feedFetchColumns in store.go,
-- only where they are missing.
