-- Enrollment policy is portable. Root and file witnesses stay on this host.
CREATE TABLE {{schema}}.memory_collections (
    collection_id         TEXT COLLATE "C" NOT NULL PRIMARY KEY,
    vault_id              TEXT COLLATE "C" NOT NULL,
    watch_name            BYTEA NOT NULL UNIQUE,
    generation            TEXT COLLATE "C" NOT NULL,
    previous_generation   TEXT COLLATE "C" NOT NULL DEFAULT '',
    base_fingerprint      TEXT COLLATE "C" NOT NULL DEFAULT '',
    exclude_json          TEXT COLLATE "C" NOT NULL DEFAULT '[]',
    exclude_patterns_json TEXT COLLATE "C" NOT NULL DEFAULT '[]',
    root_witness          TEXT COLLATE "C" NOT NULL DEFAULT '',
    UNIQUE (collection_id, watch_name)
);

-- A cursor can outlive its accepted version. Never pin the version here.
CREATE TABLE {{schema}}.memory_sources (
    watch_name         BYTEA NOT NULL,
    source_ref         BYTEA NOT NULL,
    collection_id      TEXT COLLATE "C" NOT NULL,
    lineage_id         TEXT COLLATE "C" NOT NULL,
    identity_digest    TEXT COLLATE "C" NOT NULL DEFAULT '',
    content_version_id TEXT COLLATE "C" NOT NULL,
    observed_at        TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (watch_name, source_ref),
    FOREIGN KEY (watch_name, source_ref) REFERENCES {{schema}}.watch_sources(watch_name, source_ref)
        ON UPDATE CASCADE ON DELETE CASCADE DEFERRABLE INITIALLY IMMEDIATE,
    FOREIGN KEY (collection_id, watch_name) REFERENCES {{schema}}.memory_collections(collection_id, watch_name) DEFERRABLE INITIALLY IMMEDIATE
);

-- Automatic history and explicit receipts survive path changes, but neither
-- prevents pruning. Keep one first observation per distinct path and version.
CREATE TABLE {{schema}}.memory_history (
    collection_id      TEXT COLLATE "C" NOT NULL REFERENCES {{schema}}.memory_collections(collection_id) DEFERRABLE INITIALLY IMMEDIATE,
    lineage_id         TEXT COLLATE "C" NOT NULL,
    vault_id           TEXT COLLATE "C" NOT NULL,
    path               BYTEA NOT NULL,
    node_id            BIGINT NOT NULL,
    content_version_id TEXT COLLATE "C" NOT NULL REFERENCES {{schema}}.content_versions(version_id) ON DELETE CASCADE DEFERRABLE INITIALLY IMMEDIATE,
    sha256             TEXT COLLATE "C" NOT NULL,
    size               BIGINT NOT NULL,
    observed_at        TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (collection_id, lineage_id, path, content_version_id)
);

CREATE INDEX memory_history_version ON {{schema}}.memory_history(content_version_id);

CREATE TABLE {{schema}}.memory_receipts (
    collection_id      TEXT COLLATE "C" NOT NULL REFERENCES {{schema}}.memory_collections(collection_id) DEFERRABLE INITIALLY IMMEDIATE,
    lineage_id         TEXT COLLATE "C" NOT NULL,
    vault_id           TEXT COLLATE "C" NOT NULL,
    path               BYTEA NOT NULL,
    node_id            BIGINT NOT NULL,
    content_version_id TEXT COLLATE "C" NOT NULL REFERENCES {{schema}}.content_versions(version_id) ON DELETE CASCADE DEFERRABLE INITIALLY IMMEDIATE,
    sha256             TEXT COLLATE "C" NOT NULL,
    size               BIGINT NOT NULL,
    observed_at        TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (collection_id, lineage_id, path, content_version_id, observed_at)
);

CREATE INDEX memory_receipts_version ON {{schema}}.memory_receipts(content_version_id);

CREATE INDEX memory_history_recovery
    ON {{schema}}.memory_history(collection_id, path, observed_at, content_version_id);
