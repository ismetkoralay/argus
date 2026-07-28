ALTER TABLE findings ADD COLUMN finding_hash TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_findings_hash ON findings (finding_hash);
