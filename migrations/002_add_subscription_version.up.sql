-- Adds an optimistic-lock version counter to subscriptions.
-- Existing rows default to 0; subsequent UpdateStatus calls increment it.

ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS version INT NOT NULL DEFAULT 0;
