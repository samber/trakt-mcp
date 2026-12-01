-- JWT client assertions already presented at the token endpoint (RFC 7523).
-- A jti must be used once until its assertion expires; the primary key makes
-- the insert that records it atomic, so two concurrent replays cannot both win.
CREATE TABLE oauth_client_assertions (
    jti        TEXT    PRIMARY KEY,
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
) STRICT;

CREATE INDEX oauth_client_assertions_expires_at ON oauth_client_assertions (expires_at);
