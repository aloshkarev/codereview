package store

// currentSchemaVersion is the latest migration this binary can apply.
// Opening a database whose stored version is greater is a hard error.
const currentSchemaVersion = 3

// migrations[i] brings a database from version i to i+1. Never edit a
// published slice; append a new one and bump currentSchemaVersion.
var migrations = [][]string{
	{
		`CREATE TABLE IF NOT EXISTS merge_requests (
	project_path TEXT NOT NULL,
	mr_iid INTEGER NOT NULL,
	summary_note_id INTEGER,
	closed INTEGER NOT NULL DEFAULT 0,
	closed_at INTEGER,
	last_seen_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (project_path, mr_iid)
)`,
		`CREATE TABLE IF NOT EXISTS published_findings (
	project_path TEXT NOT NULL,
	mr_iid INTEGER NOT NULL,
	fingerprint TEXT NOT NULL,
	discussion_id TEXT NOT NULL DEFAULT '',
	note_id INTEGER NOT NULL DEFAULT 0,
	path TEXT NOT NULL DEFAULT '',
	line INTEGER NOT NULL DEFAULT 0,
	severity TEXT NOT NULL DEFAULT '',
	published_at INTEGER NOT NULL DEFAULT 0,
	head_sha TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'claimed',
	claimed_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (project_path, mr_iid, fingerprint),
	FOREIGN KEY (project_path, mr_iid) REFERENCES merge_requests(project_path, mr_iid) ON DELETE CASCADE
)`,
		`CREATE INDEX IF NOT EXISTS idx_published_findings_mr ON published_findings(project_path, mr_iid)`,
		`CREATE TABLE IF NOT EXISTS runs (
	id INTEGER PRIMARY KEY,
	project_path TEXT NOT NULL,
	mr_iid INTEGER NOT NULL,
	head_sha TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL,
	finished_at INTEGER,
	tool_version TEXT NOT NULL DEFAULT '',
	findings INTEGER NOT NULL DEFAULT 0,
	degraded INTEGER NOT NULL DEFAULT 0,
	incomplete INTEGER NOT NULL DEFAULT 0,
	passes_planned INTEGER NOT NULL DEFAULT 0,
	passes_completed INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY (project_path, mr_iid) REFERENCES merge_requests(project_path, mr_iid) ON DELETE CASCADE
)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_mr ON runs(project_path, mr_iid)`,
		`CREATE INDEX IF NOT EXISTS idx_merge_requests_closed ON merge_requests(closed, closed_at)`,
	},
	{
		`ALTER TABLE merge_requests ADD COLUMN findings_pruned INTEGER NOT NULL DEFAULT 0`,
	},
	{
		`CREATE TABLE IF NOT EXISTS tombstone_fingerprints (
	project_path TEXT NOT NULL,
	mr_iid INTEGER NOT NULL,
	fingerprint TEXT NOT NULL,
	PRIMARY KEY (project_path, mr_iid, fingerprint),
	FOREIGN KEY (project_path, mr_iid) REFERENCES merge_requests(project_path, mr_iid) ON DELETE CASCADE
)`,
		`CREATE INDEX IF NOT EXISTS idx_tombstone_fingerprints_mr ON tombstone_fingerprints(project_path, mr_iid)`,
		`ALTER TABLE merge_requests ADD COLUMN pruned_fingerprints_recorded INTEGER NOT NULL DEFAULT 0`,
	},
}

const publishedCols = `project_path, mr_iid, fingerprint, discussion_id, note_id, path, line, severity, published_at, head_sha, status, claimed_at`
