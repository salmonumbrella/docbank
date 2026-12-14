-- Only the active reference prevents reclamation. The original request
-- survives release and pruning so a delayed retry cannot create another pin.
CREATE TABLE {{schema}}.memory_version_holds (
    hold_id            TEXT COLLATE "C" NOT NULL PRIMARY KEY,
    vault_id           TEXT COLLATE "C" NOT NULL,
    collection_id      TEXT COLLATE "C" NOT NULL,
    owner              TEXT COLLATE "C" NOT NULL,
    idempotency_key    TEXT COLLATE "C" NOT NULL,
    reason             TEXT COLLATE "C" NOT NULL,
    lineage_id         TEXT COLLATE "C" NOT NULL,
    path               BYTEA NOT NULL,
    node_id            BIGINT NOT NULL,
    content_version_id TEXT COLLATE "C" NOT NULL,
    sha256             TEXT COLLATE "C" NOT NULL,
    size               BIGINT NOT NULL,
    observed_at        TEXT COLLATE "C" NOT NULL,
    created_at         TEXT COLLATE "C" NOT NULL,
    released_at        TEXT COLLATE "C",
    active_version_id  TEXT COLLATE "C" REFERENCES {{schema}}.content_versions(version_id) DEFERRABLE INITIALLY IMMEDIATE,
    UNIQUE (vault_id, collection_id, owner, idempotency_key)
);
CREATE INDEX memory_version_holds_active
    ON {{schema}}.memory_version_holds(active_version_id) WHERE active_version_id IS NOT NULL;
CREATE INDEX memory_version_holds_collection
    ON {{schema}}.memory_version_holds(collection_id, hold_id);
