-- +goose Up
-- 090_template_imports.sql: which published workflow a template was imported from.
CREATE TABLE template_imports (
    template_id   TEXT PRIMARY KEY REFERENCES workflow_templates(id) ON DELETE CASCADE,
    source_id     TEXT NOT NULL,
    source_name   TEXT NOT NULL,
    entry_id      TEXT NOT NULL,
    entry_label   TEXT NOT NULL,
    entry_version TEXT NOT NULL,
    entry_digest  TEXT NOT NULL,
    bundle_digest TEXT NOT NULL,
    template_key  TEXT NOT NULL,
    -- The slots and suggested rules, as a workfort.flow.v1.WorkflowBundle. Nothing runs them.
    kept          TEXT NOT NULL,
    imported_at   TIMESTAMPTZ NOT NULL,
    UNIQUE (source_id, entry_id, entry_digest, template_key)
);

-- +goose Down
DROP TABLE template_imports;
