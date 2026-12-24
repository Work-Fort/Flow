-- +goose Up
-- A rule run can be retried by hand: id names it in the API, state_json holds
-- its event and the actions it is finished with (empty for older runs), and
-- retries counts the retries. warnings_json lists what went wrong in a run that
-- succeeded all the same.
ALTER TABLE rule_runs ADD COLUMN id TEXT NOT NULL DEFAULT '';
ALTER TABLE rule_runs ADD COLUMN warnings_json TEXT NOT NULL DEFAULT '';
ALTER TABLE rule_runs ADD COLUMN retries INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rule_runs ADD COLUMN state_json TEXT NOT NULL DEFAULT '';
UPDATE rule_runs SET id = 'run_' || lower(hex(randomblob(8)));
CREATE UNIQUE INDEX idx_rule_runs_id ON rule_runs(id);

-- +goose Down
DROP INDEX idx_rule_runs_id;
ALTER TABLE rule_runs DROP COLUMN state_json;
ALTER TABLE rule_runs DROP COLUMN retries;
ALTER TABLE rule_runs DROP COLUMN warnings_json;
ALTER TABLE rule_runs DROP COLUMN id;
