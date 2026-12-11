-- People sign in with Google. A human actor gets the email it signs in
-- with; sessions hold the signed-in browsers (the cookie carries a random
-- token, the table only its SHA-256).
ALTER TABLE actors ADD COLUMN email TEXT;
CREATE UNIQUE INDEX actors_email ON actors (email) WHERE email IS NOT NULL;

CREATE TABLE sessions (
    token_hash TEXT    PRIMARY KEY,
    actor_id   INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    expires_at TEXT    NOT NULL
);
CREATE INDEX sessions_actor ON sessions (actor_id);
