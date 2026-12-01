ALTER TABLE users ADD COLUMN identity_source TEXT NOT NULL DEFAULT 'star_account'
 CHECK(identity_source IN ('star_account','atlas_local'));

CREATE TABLE local_credentials(
 user_id TEXT PRIMARY KEY REFERENCES users(id),
 username TEXT NOT NULL,
 username_key TEXT NOT NULL UNIQUE,
 password_hash TEXT NOT NULL,
 password_reset_required INTEGER NOT NULL DEFAULT 0 CHECK(password_reset_required IN (0,1)),
 deactivated_at INTEGER,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE INDEX local_credentials_created ON local_credentials(created_at,user_id);

CREATE TABLE app_settings(
 key TEXT PRIMARY KEY,
 value TEXT NOT NULL,
 updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

INSERT INTO schema_migrations VALUES(13,'013_atlas_accounts',unixepoch());
