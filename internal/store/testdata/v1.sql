-- A database as schema version 1 left it. Frozen: never edit it to follow a
-- change of the schema. A change needs a new migration, and this file shows
-- that the data of an older database survives it.
-- Times are nanoseconds since 1970. JSON is kept as the original text.

CREATE TABLE agents (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	guid TEXT NOT NULL UNIQUE,
	type TEXT NOT NULL,
	name TEXT NOT NULL,
	options TEXT NOT NULL DEFAULT '{}',
	memory TEXT NOT NULL DEFAULT '{}',
	schedule TEXT NOT NULL DEFAULT 'never',
	keep_events_for INTEGER NOT NULL DEFAULT 0, -- seconds, 0 is forever
	propagate_immediately INTEGER NOT NULL DEFAULT 0,
	disabled INTEGER NOT NULL DEFAULT 0,
	placeholder INTEGER NOT NULL DEFAULT 0,     -- the type is not supported
	extra TEXT NOT NULL DEFAULT '{}',           -- scenario fields we do not know
	position INTEGER NOT NULL DEFAULT 0,        -- the last event handled
	next_run_at INTEGER,                        -- NULL: the engine works it out
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	enabled_at INTEGER NOT NULL,
	-- What the screens need of the runs, so that lists stay fast.
	last_run_id INTEGER,
	last_run_at INTEGER,
	last_error TEXT NOT NULL DEFAULT '',
	failing_since INTEGER,
	last_event_at INTEGER,
	last_receive_at INTEGER,
	empty_runs INTEGER NOT NULL DEFAULT 0       -- runs in a row that matched nothing
);
CREATE INDEX agents_due ON agents(next_run_at) WHERE disabled = 0 AND placeholder = 0;
CREATE INDEX agents_name ON agents(name COLLATE NOCASE, id);

CREATE TABLE links (
	source_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	receiver_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	after_event INTEGER NOT NULL,               -- only later events pass
	PRIMARY KEY (source_id, receiver_id)
) WITHOUT ROWID;
CREATE INDEX links_receiver ON links(receiver_id);

CREATE TABLE control_links (
	controller_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	target_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	PRIMARY KEY (controller_id, target_id)
) WITHOUT ROWID;
CREATE INDEX control_links_target ON control_links(target_id);

CREATE TABLE scenarios (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	guid TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	source_url TEXT NOT NULL DEFAULT '',
	extra TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE scenario_agents (
	scenario_id INTEGER NOT NULL REFERENCES scenarios(id) ON DELETE CASCADE,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	place INTEGER NOT NULL DEFAULT 0,           -- order in the file
	PRIMARY KEY (scenario_id, agent_id)
) WITHOUT ROWID;
CREATE INDEX scenario_agents_agent ON scenario_agents(agent_id);

CREATE TABLE events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	payload TEXT NOT NULL,
	parent_id INTEGER,                          -- the event that led to this one
	run_id INTEGER,
	hops INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER
);
CREATE INDEX events_agent ON events(agent_id, id);
CREATE INDEX events_parent ON events(parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX events_run ON events(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX events_created ON events(created_at, agent_id);
CREATE INDEX events_expiry ON events(expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	trigger TEXT NOT NULL CHECK (trigger IN ('check', 'receive', 'web')),
	state TEXT NOT NULL CHECK (state IN ('waiting', 'running', 'done', 'failed')),
	manual INTEGER NOT NULL DEFAULT 0,          -- asked for by a person
	attempt INTEGER NOT NULL DEFAULT 0,
	retry_of INTEGER,
	planned_at INTEGER NOT NULL,
	started_at INTEGER,
	finished_at INTEGER,
	error TEXT NOT NULL DEFAULT '',
	http_status INTEGER NOT NULL DEFAULT 0,
	matches TEXT NOT NULL DEFAULT '[]',
	events_made INTEGER NOT NULL DEFAULT 0,
	event_ids TEXT NOT NULL DEFAULT '[]',       -- the events received, ascending
	last_event INTEGER,                         -- the last of them
	skipped INTEGER NOT NULL DEFAULT 0          -- checks that came due meanwhile
);
CREATE UNIQUE INDEX runs_waiting ON runs(agent_id, trigger) WHERE state = 'waiting' AND manual = 0;
CREATE UNIQUE INDEX runs_running ON runs(agent_id) WHERE state = 'running';
CREATE INDEX runs_queue ON runs(planned_at, id) WHERE state = 'waiting';
CREATE INDEX runs_agent ON runs(agent_id, id);
CREATE INDEX runs_events ON runs(agent_id, last_event) WHERE last_event IS NOT NULL;
CREATE INDEX runs_finished ON runs(finished_at) WHERE finished_at IS NOT NULL;

CREATE TABLE run_logs (
	id INTEGER PRIMARY KEY,
	run_id INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
	at INTEGER NOT NULL,
	level TEXT NOT NULL,
	message TEXT NOT NULL
);
CREATE INDEX run_logs_run ON run_logs(run_id, id);

CREATE TABLE credentials (
	name TEXT PRIMARY KEY,
	value BLOB NOT NULL,                        -- encrypted by the caller
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE admin (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	name TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE sessions (
	token_hash TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL,
	seen_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX sessions_expiry ON sessions(expires_at);

INSERT INTO agents (id, guid, type, name, options, memory, schedule, keep_events_for, position, next_run_at, created_at, updated_at, enabled_at) VALUES
	(1, 'g-reader', 'Agents::WebsiteAgent', 'Reader', '{"b":1,"a":2}', '{"seen":["x"]}', 'every_1h', 3600, 0, 1900000000000000000, 1000, 2000, 1000),
	(2, 'g-mailer', 'Agents::EmailAgent', 'Mailer', '{}', '{}', 'never', 0, 1, NULL, 1000, 2000, 1000);
INSERT INTO links VALUES (1, 2, 0);
INSERT INTO control_links VALUES (2, 1);
INSERT INTO scenarios (id, guid, name, created_at, updated_at) VALUES (1, 'g-scenario', 'News', 1000, 1000);
INSERT INTO scenario_agents VALUES (1, 1, 0), (1, 2, 1);
INSERT INTO events (id, agent_id, payload, run_id, hops, created_at) VALUES
	(1, 1, '{"title":"first"}', 1, 1, 3000),
	(2, 1, '{"title":"second"}', 1, 1, 3000);
INSERT INTO runs (id, agent_id, trigger, state, planned_at, started_at, finished_at, events_made, event_ids, last_event, attempt, retry_of, error) VALUES
	(1, 1, 'check', 'done', 3000, 3000, 3500, 2, '[]', NULL, 0, NULL, ''),
	(2, 2, 'receive', 'failed', 4000, 4000, 4500, 0, '[2]', 2, 0, NULL, 'no mail server'),
	(3, 2, 'receive', 'waiting', 5000, NULL, NULL, 0, '[2]', NULL, 1, 2, '');
INSERT INTO run_logs VALUES (1, 2, 4500, 'error', 'no mail server');
INSERT INTO credentials VALUES ('token', X'00FF10', 1000, 1000);
INSERT INTO settings VALUES ('engine.zone', 'Asia/Kolkata');
INSERT INTO admin VALUES (1, 'admin', 'hash', 1000, 1000);
INSERT INTO sessions VALUES ('s', 1000, 1000, 1900000000000000000);
PRAGMA user_version = 1;
