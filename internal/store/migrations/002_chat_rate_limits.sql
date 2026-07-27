-- Per-client rate limiting for question asking (spec §29: the LLM path is the
-- only one that spends money and the only one a stranger can drive).
--
-- In Postgres rather than in process memory so a restart cannot hand every
-- client a fresh daily allowance, and so several API processes share one
-- budget instead of one each.
CREATE TABLE chat_rate_limits (
	-- Whoever the request is attributed to. Today the client IP; when the API
	-- grows authentication this becomes the account ID and the rows carry over.
	client_key      TEXT        PRIMARY KEY,
	-- UTC day the counter belongs to. A request on a new day resets the count
	-- rather than needing a sweeper job.
	window_day      DATE        NOT NULL,
	request_count   INTEGER     NOT NULL DEFAULT 0,
	last_request_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	CONSTRAINT chat_rate_limits_count_non_negative CHECK (request_count >= 0)
);

-- Supports pruning rows for days that have rolled over.
CREATE INDEX chat_rate_limits_window_day_idx ON chat_rate_limits (window_day);
