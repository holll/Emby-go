-- Fresh SQLite schema captured from Emby-go v2.4.0 (schema 29).

CREATE TABLE schema_migrations (
	version INTEGER PRIMARY KEY, checksum TEXT NOT NULL, applied_at TEXT NOT NULL
);

CREATE TABLE libraries (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, path TEXT UNIQUE NOT NULL, type TEXT DEFAULT 'movies', enabled INTEGER DEFAULT 1, sort_order INTEGER NOT NULL DEFAULT 0);

CREATE TABLE movies (id INTEGER PRIMARY KEY AUTOINCREMENT, library_id INTEGER NOT NULL, source_path TEXT UNIQUE NOT NULL, file_size INTEGER DEFAULT 0, file_mtime TEXT, source_protocol TEXT, source_container TEXT, number TEXT, status TEXT NOT NULL, nfo_path TEXT, output_dir TEXT, title TEXT, original_title TEXT, plot TEXT, year INTEGER, premiered TEXT, rating REAL, director TEXT, series TEXT, maker TEXT, label TEXT, collection TEXT, official_rating TEXT, sortname TEXT, taglines TEXT, provider_id TEXT, genres TEXT, tags TEXT, studios TEXT, poster_path TEXT, backdrop_path TEXT, landscape_path TEXT, runtime_seconds INTEGER DEFAULT 0, additional_parts TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, last_scrape_at TEXT, last_scrape_error TEXT, extra_backdrops TEXT NOT NULL DEFAULT '[]', auto_marks TEXT NOT NULL DEFAULT '[]', alternate_versions TEXT NOT NULL DEFAULT '[]', version_group_key TEXT NOT NULL DEFAULT '', version_tags TEXT NOT NULL DEFAULT '[]', version_nfo_path TEXT NOT NULL DEFAULT '', FOREIGN KEY(library_id) REFERENCES libraries(id));

CREATE TABLE api_probe (id INTEGER PRIMARY KEY AUTOINCREMENT, method TEXT, path TEXT, query TEXT, body_preview TEXT, created_at TEXT NOT NULL);

CREATE TABLE actors (name TEXT PRIMARY KEY, avatar_url TEXT, avatar_tag TEXT, updated_at TEXT);

CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '');

CREATE TABLE movie_actors (movie_id INTEGER, actor_name TEXT, PRIMARY KEY(movie_id, actor_name), FOREIGN KEY(movie_id) REFERENCES movies(id) ON DELETE CASCADE, FOREIGN KEY(actor_name) REFERENCES actors(name));

CREATE TABLE movie_features (movie_id INTEGER NOT NULL, kind TEXT NOT NULL, value TEXT NOT NULL, weight INTEGER NOT NULL, PRIMARY KEY(movie_id, kind, value), FOREIGN KEY(movie_id) REFERENCES movies(id) ON DELETE CASCADE);

CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '0');

CREATE TABLE administrators (id INTEGER PRIMARY KEY CHECK(id=1), username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, created_at TEXT NOT NULL);

CREATE TABLE access_tokens (token TEXT PRIMARY KEY, created_at TEXT NOT NULL, expires_at INTEGER, user_id INTEGER NOT NULL DEFAULT 1, auth_generation INTEGER NOT NULL DEFAULT 1);

CREATE TABLE api_keys (key TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, key_hash TEXT, key_prefix TEXT, user_id INTEGER NOT NULL DEFAULT 1, stable_id TEXT, version INTEGER NOT NULL DEFAULT 1, rotated_at TEXT);

CREATE TABLE scheduled_tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, type TEXT NOT NULL, cron TEXT NOT NULL, params TEXT NOT NULL DEFAULT '{}', enabled INTEGER NOT NULL DEFAULT 1, last_run_at TEXT, last_status TEXT, last_message TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);

CREATE INDEX idx_movies_library_status ON movies(library_id,status);

CREATE INDEX idx_movies_status ON movies(status);

CREATE INDEX idx_movies_collection ON movies(collection);

CREATE INDEX idx_movie_features_lookup ON movie_features(kind,value,movie_id);

CREATE INDEX idx_api_keys_hash ON api_keys(key_hash);

CREATE TABLE edit_failures(
		movie_id INTEGER PRIMARY KEY REFERENCES movies(id) ON DELETE CASCADE,
		code TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 1,
		first_failed_at TEXT NOT NULL,
		last_failed_at TEXT NOT NULL
	);

CREATE INDEX idx_edit_failures_last ON edit_failures(last_failed_at);

CREATE INDEX idx_movie_actors_actor_movie ON movie_actors(actor_name, movie_id);

CREATE INDEX idx_movies_visible_title ON movies(title, id) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_visible_library_title ON movies(library_id, title, id) WHERE status IN ('success','manual');

CREATE TABLE "userdata" (
		user_id INTEGER NOT NULL DEFAULT 1,
		movie_id INTEGER NOT NULL REFERENCES movies(id) ON DELETE CASCADE,
		position_ticks INTEGER DEFAULT 0,
		play_count INTEGER DEFAULT 0,
		played INTEGER DEFAULT 0,
		last_played_at TEXT,
		last_stopped_ticks INTEGER DEFAULT -1,
		is_favorite INTEGER NOT NULL DEFAULT 0,
		likes INTEGER NOT NULL DEFAULT 0,
		hide_from_resume INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY(user_id, movie_id)
	);

CREATE INDEX idx_userdata_user_movie ON userdata(user_id, movie_id);

CREATE TABLE login_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER,
		name TEXT NOT NULL,
		ip TEXT,
		success INTEGER NOT NULL,
		created_at TEXT NOT NULL
	);

CREATE INDEX idx_login_events_created ON login_events(created_at);

CREATE TABLE "playback_sessions" (
		user_id INTEGER NOT NULL DEFAULT 1,
		session_key TEXT NOT NULL,
		movie_id INTEGER NOT NULL REFERENCES movies(id) ON DELETE CASCADE,
		device_id TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL,
		last_event_seq INTEGER NOT NULL DEFAULT 0,
		position_ticks INTEGER NOT NULL DEFAULT 0,
		stopped INTEGER NOT NULL DEFAULT 0,
		stopped_at TEXT, last_activity_at TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(user_id, session_key)
	);

CREATE INDEX idx_playback_sessions_movie ON playback_sessions(movie_id);

CREATE TABLE "playback_events" (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL DEFAULT 1,
		session_key TEXT NOT NULL,
		seq INTEGER NOT NULL,
		kind TEXT NOT NULL,
		position_ticks INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		UNIQUE(user_id, session_key, seq),
		FOREIGN KEY(user_id, session_key) REFERENCES playback_sessions(user_id, session_key) ON DELETE CASCADE
	);

CREATE INDEX idx_playback_events_session ON playback_events(user_id, session_key, seq);

CREATE INDEX idx_userdata_movie ON userdata(movie_id);

CREATE INDEX idx_login_events_user_created ON login_events(user_id, created_at);

CREATE TABLE admin_audit_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		method TEXT NOT NULL,
		path TEXT NOT NULL,
		status INTEGER NOT NULL,
		created_at TEXT NOT NULL
	);

CREATE INDEX idx_admin_audit_created ON admin_audit_events(created_at);

CREATE TABLE "users" (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  is_admin INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  auth_generation INTEGER NOT NULL DEFAULT 1
 );

CREATE TABLE user_libraries (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  library_id INTEGER NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
  PRIMARY KEY(user_id,library_id)
 );

CREATE INDEX idx_user_libraries_library ON user_libraries(library_id);

CREATE UNIQUE INDEX idx_api_keys_stable_id ON api_keys(stable_id);

CREATE TABLE scan_groups (
		library_id INTEGER NOT NULL,
		group_key TEXT NOT NULL,
		fingerprint_version INTEGER NOT NULL,
		fingerprint TEXT NOT NULL,
		outcome TEXT NOT NULL,
		PRIMARY KEY (library_id, group_key),
		FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
	);

CREATE TABLE scan_group_sources (
		library_id INTEGER NOT NULL,
		group_key TEXT NOT NULL,
		source_path TEXT NOT NULL,
		role TEXT NOT NULL,
		expected_movie_id INTEGER,
		PRIMARY KEY (library_id, group_key, source_path),
		FOREIGN KEY (library_id, group_key) REFERENCES scan_groups(library_id, group_key) ON DELETE CASCADE
	);

CREATE INDEX idx_scan_group_sources_path ON scan_group_sources(library_id, source_path);

CREATE TABLE task_records (
	id INTEGER PRIMARY KEY,
	type TEXT NOT NULL,
	status TEXT NOT NULL,
	library_id INTEGER NOT NULL DEFAULT 0,
	mode TEXT NOT NULL DEFAULT '',
	allow_empty INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	started_at TEXT NOT NULL DEFAULT '',
	finished_at TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	result_json TEXT NOT NULL DEFAULT ''
);

CREATE TABLE webhook_deliveries (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	event TEXT NOT NULL,
	item_id TEXT NOT NULL DEFAULT '',
	target_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	error_code TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE INDEX idx_movies_visible_year ON movies(year, id) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_visible_premiered ON movies(premiered, id) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_visible_created_at ON movies(created_at, id) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_visible_rating ON movies(rating, id) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_visible_sortname ON movies(COALESCE(NULLIF(sortname, ''), title), id) WHERE status IN ('success','manual');

CREATE VIRTUAL TABLE movies_fts USING fts5(title, original_title, number, tokenize='trigram');

CREATE TRIGGER movies_fts_insert AFTER INSERT ON movies
		BEGIN
			INSERT INTO movies_fts(rowid, title, original_title, number)
			VALUES (new.id, new.title, new.original_title, new.number);
		END;

CREATE TRIGGER movies_fts_update AFTER UPDATE OF title, original_title, number ON movies
		BEGIN
			DELETE FROM movies_fts WHERE rowid=old.id;
			INSERT INTO movies_fts(rowid, title, original_title, number)
			VALUES (new.id, new.title, new.original_title, new.number);
		END;

CREATE TRIGGER movies_fts_delete AFTER DELETE ON movies
		BEGIN
			DELETE FROM movies_fts WHERE rowid=old.id;
		END;

CREATE TABLE collection_covers (
		collection TEXT PRIMARY KEY,
		path TEXT NOT NULL,
		source_hash TEXT NOT NULL,
		algorithm TEXT NOT NULL,
		width INTEGER NOT NULL,
		height INTEGER NOT NULL,
		applied_at TEXT NOT NULL
	);

CREATE TABLE library_covers (
		library_id INTEGER PRIMARY KEY,
		path TEXT NOT NULL,
		source_hash TEXT NOT NULL,
		algorithm TEXT NOT NULL,
		width INTEGER NOT NULL,
		height INTEGER NOT NULL,
		applied_at TEXT NOT NULL
	);

CREATE INDEX idx_movies_visible_recent ON movies(created_at DESC, id ASC) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_visible_library_recent ON movies(library_id, created_at DESC, id ASC) WHERE status IN ('success','manual');

CREATE INDEX idx_movies_version_group ON movies(library_id, version_group_key) WHERE version_group_key <> '';

CREATE TABLE library_paths (library_id INTEGER NOT NULL, path TEXT NOT NULL UNIQUE, position INTEGER NOT NULL, PRIMARY KEY(library_id, position), FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE);
