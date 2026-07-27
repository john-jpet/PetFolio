-- PetFolio operational schema (spec §25.1, §26).
-- Postgres owns registry, sync state, webhook dedup and search documents.
-- Neo4j owns the knowledge graph itself.

CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- ---------------------------------------------------------------------------
-- Repository registry (spec §8.1, §26.1)
-- ---------------------------------------------------------------------------
CREATE TABLE repositories (
    id                         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    github_repository_id       BIGINT      NOT NULL UNIQUE,
    github_installation_id     BIGINT,
    owner                      TEXT        NOT NULL,
    name                       TEXT        NOT NULL,
    visibility                 TEXT        NOT NULL DEFAULT 'public',
    default_branch             TEXT        NOT NULL,
    indexed_branch             TEXT        NOT NULL,

    -- Checkpoint pair. indexed_commit advances only after a fully successful
    -- structural sync (spec §9.4); target_commit is updated by webhooks.
    indexed_commit             CHAR(40),
    target_commit              CHAR(40),

    status                     TEXT        NOT NULL DEFAULT 'registered',
    parser_config              JSONB       NOT NULL DEFAULT '{}'::jsonb,
    -- Latest parser version used per language (spec §11.7), e.g. {"go":"1.0.0"}.
    parser_versions            JSONB       NOT NULL DEFAULT '{}'::jsonb,
    graph_schema_version       TEXT        NOT NULL DEFAULT '1.0.0',
    semantic_extractor_version TEXT        NOT NULL DEFAULT '1.0.0',

    last_webhook_at            TIMESTAMPTZ,
    last_sync_at               TIMESTAMPTZ,
    last_reconciled_at         TIMESTAMPTZ,
    last_error                 TEXT,
    retry_count                INTEGER     NOT NULL DEFAULT 0,
    rebuild_required           BOOLEAN     NOT NULL DEFAULT FALSE,

    created_at                 TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                 TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT repositories_status_valid CHECK (status IN (
        'registered', 'cloning', 'initial_index', 'ready', 'sync_queued',
        'syncing', 'enriching', 'failed', 'rebuild_required', 'disabled', 'deleted'
    )),
    CONSTRAINT repositories_visibility_valid CHECK (visibility IN ('public', 'private', 'internal'))
);

CREATE INDEX repositories_status_idx ON repositories (status);
CREATE UNIQUE INDEX repositories_owner_name_idx ON repositories (lower(owner), lower(name));

-- A repository is "behind" when target_commit has moved past indexed_commit.
-- Partial index keeps the reconciliation scan (§9.7) cheap as the registry grows.
CREATE INDEX repositories_behind_idx ON repositories (id)
    WHERE target_commit IS DISTINCT FROM indexed_commit;

-- ---------------------------------------------------------------------------
-- Synchronization jobs (spec §26.2), with resumable stage tracking (§9.5)
-- ---------------------------------------------------------------------------
CREATE TABLE sync_jobs (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    repository_id      UUID        NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    indexed_commit     CHAR(40),
    target_commit      CHAR(40)    NOT NULL,
    fencing_token      BIGINT,
    stage              TEXT        NOT NULL DEFAULT 'acquired_lock',
    status             TEXT        NOT NULL DEFAULT 'queued',
    attempt            INTEGER     NOT NULL DEFAULT 1,
    changed_file_count INTEGER,
    parsed_file_count  INTEGER,
    mutation_count     INTEGER,
    started_at         TIMESTAMPTZ,
    completed_at       TIMESTAMPTZ,
    heartbeat_at       TIMESTAMPTZ,
    error_code         TEXT,
    error_message      TEXT,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT sync_jobs_stage_valid CHECK (stage IN (
        'acquired_lock', 'fetched_repository', 'calculated_diff', 'parsed_files',
        'generated_mutations', 'applied_graph', 'resolved_edges',
        'advanced_checkpoint', 'queued_enrichment', 'complete'
    )),
    CONSTRAINT sync_jobs_status_valid CHECK (status IN (
        'queued', 'running', 'succeeded', 'partial', 'failed', 'abandoned'
    ))
);

CREATE INDEX sync_jobs_repository_created_idx ON sync_jobs (repository_id, created_at DESC);

-- Enforces spec §9.2 / acceptance criterion 9: at most one active mutation job
-- per repository. A second insert of a queued/running job fails outright rather
-- than racing a lock check.
CREATE UNIQUE INDEX sync_jobs_one_active_per_repo_idx ON sync_jobs (repository_id)
    WHERE status IN ('queued', 'running');

-- Sweep index for abandoned-job recovery (§8.3): find running jobs with a stale heartbeat.
CREATE INDEX sync_jobs_stale_heartbeat_idx ON sync_jobs (heartbeat_at)
    WHERE status = 'running';

-- ---------------------------------------------------------------------------
-- Repository locks with fencing tokens (spec §9.2)
-- ---------------------------------------------------------------------------
-- Strictly increasing across the deployment. A worker stamps its token onto
-- graph mutations; an expired worker holding an older token is rejected before
-- it can clobber a newer worker's writes.
CREATE SEQUENCE repository_fencing_token_seq AS BIGINT START 1;

CREATE TABLE repository_locks (
    repository_id UUID PRIMARY KEY REFERENCES repositories(id) ON DELETE CASCADE,
    owner_id      TEXT        NOT NULL,
    fencing_token BIGINT      NOT NULL,
    acquired_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    heartbeat_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at    TIMESTAMPTZ NOT NULL
);

CREATE INDEX repository_locks_expires_idx ON repository_locks (expires_at);

-- ---------------------------------------------------------------------------
-- Webhook delivery log (spec §26.3, §28.1)
-- ---------------------------------------------------------------------------
-- delivery_id is the primary key, so a replayed GitHub delivery collides on
-- insert and is dropped. This is what makes duplicate-webhook safety 100%
-- (spec §32.1) rather than best-effort.
CREATE TABLE webhook_deliveries (
    delivery_id   TEXT PRIMARY KEY,
    event_type    TEXT        NOT NULL,
    repository_id UUID        REFERENCES repositories(id) ON DELETE SET NULL,
    payload_hash  TEXT        NOT NULL,
    received_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    processed_at  TIMESTAMPTZ
);

CREATE INDEX webhook_deliveries_repository_idx ON webhook_deliveries (repository_id, received_at DESC);
CREATE INDEX webhook_deliveries_unprocessed_idx ON webhook_deliveries (received_at)
    WHERE processed_at IS NULL;

-- ---------------------------------------------------------------------------
-- Search documents: text + embeddings for hybrid retrieval (spec §19.2)
-- ---------------------------------------------------------------------------
CREATE TABLE search_documents (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Stable graph node id this document describes (spec §12).
    entity_id     TEXT        NOT NULL,
    entity_type   TEXT        NOT NULL,
    repository_id UUID        NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    project_id    TEXT,

    text          TEXT        NOT NULL,
    content_hash  TEXT        NOT NULL,
    source_commit CHAR(40),
    source_file   TEXT,
    start_line    INTEGER,
    end_line      INTEGER,

    -- Embedding provenance (spec §19.4). Recorded per row so changing the model
    -- triggers targeted re-embedding rather than a graph rebuild.
    embedding       vector(384),
    embedding_model TEXT,
    embedding_dim   INTEGER,
    embedded_at     TIMESTAMPTZ,

    metadata      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    active        BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- Generated so full-text stays in lockstep with text; no trigger to drift.
    tsv           tsvector GENERATED ALWAYS AS (to_tsvector('english', text)) STORED
);

-- One live document per entity per content hash; re-indexing unchanged content
-- is a no-op upsert rather than a duplicate row.
CREATE UNIQUE INDEX search_documents_entity_hash_idx ON search_documents (entity_id, content_hash);
CREATE INDEX search_documents_repository_idx ON search_documents (repository_id) WHERE active;
CREATE INDEX search_documents_entity_type_idx ON search_documents (entity_type) WHERE active;
CREATE INDEX search_documents_tsv_idx ON search_documents USING GIN (tsv);

-- HNSW for cosine similarity. Built on the active set at query time via filter;
-- pgvector applies the index then post-filters on `active`.
CREATE INDEX search_documents_embedding_idx ON search_documents
    USING hnsw (embedding vector_cosine_ops);

-- Rows still awaiting an embedding pass (spec §28.5: enrichment is eventually
-- consistent and must not block structural sync).
CREATE INDEX search_documents_pending_embedding_idx ON search_documents (created_at)
    WHERE embedding IS NULL AND active;
