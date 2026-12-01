ALTER TABLE user_settings ADD COLUMN onboarding_profile_completed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_settings ADD COLUMN onboarding_completed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_settings ADD COLUMN keep_original_images INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_settings ADD COLUMN profile_alias_customized INTEGER NOT NULL DEFAULT 0;
UPDATE user_settings SET onboarding_profile_completed=1,onboarding_completed=1;

ALTER TABLE media ADD COLUMN original_body BLOB;
ALTER TABLE media ADD COLUMN original_mime TEXT NOT NULL DEFAULT '';
ALTER TABLE media ADD COLUMN quota_bytes INTEGER NOT NULL DEFAULT 0;
UPDATE media SET original_mime=mime,quota_bytes=MAX(0,length(body)-28) WHERE removed_at IS NULL AND mime<>'image/webp';

CREATE TABLE wallets(
 user_id TEXT PRIMARY KEY REFERENCES users(id),
 balance INTEGER NOT NULL DEFAULT 0 CHECK(balance>=0),
 updated_at INTEGER NOT NULL
);
INSERT INTO wallets(user_id,balance,updated_at) SELECT id,0,unixepoch() FROM users;
CREATE TRIGGER wallet_for_user AFTER INSERT ON users BEGIN
 INSERT OR IGNORE INTO wallets(user_id,balance,updated_at) VALUES(new.id,0,unixepoch());
END;

CREATE TABLE wallet_transactions(
 id TEXT PRIMARY KEY,
 initiator_id TEXT NOT NULL REFERENCES users(id),
 recipient_id TEXT NOT NULL REFERENCES users(id),
 kind TEXT NOT NULL CHECK(kind IN ('post_reward','post_tip','transfer')),
 amount INTEGER NOT NULL CHECK(amount>0),
 object_id TEXT NOT NULL DEFAULT '',
 request_id TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 UNIQUE(initiator_id,request_id),
 CHECK(initiator_id<>recipient_id OR kind='post_reward')
);
CREATE INDEX wallet_transactions_recent ON wallet_transactions(initiator_id,created_at DESC,id);
CREATE INDEX wallet_transactions_recipient ON wallet_transactions(recipient_id,created_at DESC,id);

CREATE TABLE wallet_ledger(
 id TEXT PRIMARY KEY,
 transaction_id TEXT NOT NULL REFERENCES wallet_transactions(id),
 user_id TEXT NOT NULL REFERENCES users(id),
 amount INTEGER NOT NULL CHECK(amount<>0),
 created_at INTEGER NOT NULL,
 UNIQUE(transaction_id,user_id)
);
CREATE INDEX wallet_ledger_user_recent ON wallet_ledger(user_id,created_at DESC,id);

CREATE TABLE collectibles(
 id TEXT PRIMARY KEY,
 owner_id TEXT NOT NULL REFERENCES users(id),
 transaction_id TEXT NOT NULL UNIQUE REFERENCES wallet_transactions(id),
 title TEXT NOT NULL,
 created_at INTEGER NOT NULL
);
CREATE INDEX collectibles_owner_recent ON collectibles(owner_id,created_at DESC,id);

INSERT INTO schema_migrations VALUES(12,'012_economy_media',unixepoch());
