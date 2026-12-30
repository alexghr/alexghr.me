CREATE TABLE reads (
  id             INTEGER PRIMARY KEY,
  request_id     TEXT NOT NULL UNIQUE,
  path           TEXT NOT NULL,
  query          TEXT NOT NULL,
  fragment       TEXT NOT NULL,
  user_agent     TEXT,
  referrer       TEXT,
  country        TEXT,
  read_time_ms   NUMBER NOT NULL,
  scroll_percent NUMBER NOT NULL,
  created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')) -- ISO 8601
);

CREATE INDEX reads_created_at_idx        ON reads(created_at);
CREATE INDEX readss_path_created_at_idx  ON reads(path, created_at);
