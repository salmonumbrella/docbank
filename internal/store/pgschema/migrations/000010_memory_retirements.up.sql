-- A final missing binding owns its archive node. Retirement never pins bytes.
CREATE TABLE {{schema}}.memory_retirements (
    collection_id      TEXT COLLATE "C" NOT NULL,
    lineage_id         TEXT COLLATE "C" NOT NULL,
    watch_name         BYTEA NOT NULL,
    generation         TEXT COLLATE "C" NOT NULL,
    source_ref         BYTEA NOT NULL,
    node_id            BIGINT NOT NULL REFERENCES {{schema}}.nodes(id) ON DELETE CASCADE DEFERRABLE INITIALLY IMMEDIATE,
    content_version_id TEXT COLLATE "C" NOT NULL,
    sha256             TEXT COLLATE "C" NOT NULL,
    size               BIGINT NOT NULL,
    observed_at        TEXT COLLATE "C" NOT NULL,
    reason             TEXT COLLATE "C" NOT NULL,
    next_lineage_id    TEXT COLLATE "C" NOT NULL,
    retired_at         TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (collection_id, lineage_id),
    FOREIGN KEY (collection_id, watch_name) REFERENCES {{schema}}.memory_collections(collection_id, watch_name) DEFERRABLE INITIALLY IMMEDIATE
);
CREATE INDEX memory_retirements_node ON {{schema}}.memory_retirements(node_id, reason);
CREATE UNIQUE INDEX memory_sources_lineage ON {{schema}}.memory_sources(collection_id, lineage_id);

-- Only the local cursor can attest a retry of a discontinuous capture.
ALTER TABLE {{schema}}.memory_sources ADD COLUMN gap_generation TEXT COLLATE "C" NOT NULL DEFAULT '';
