-- +goose Up
-- save_work gives a worker the long grace of an operator's stop, to push its
-- unpushed work.
ALTER TABLE worker_teardowns ADD COLUMN save_work BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE worker_teardowns DROP COLUMN save_work;
