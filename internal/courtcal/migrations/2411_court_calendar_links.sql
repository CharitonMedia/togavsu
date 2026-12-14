-- +goose Up
-- A notice and its attachment are one filing even when their date fingerprints differ.
-- The pair is stored once, with the lower file id first.
CREATE TABLE court_calendar_links (
  file_a TEXT NOT NULL,
  file_b TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  PRIMARY KEY (file_a, file_b)
);

-- +goose Down
DROP TABLE court_calendar_links;
