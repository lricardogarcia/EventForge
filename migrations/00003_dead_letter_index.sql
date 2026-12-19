-- +goose Up
-- The scheduler reports the number of dead-lettered deliveries every few seconds.
CREATE INDEX deliveries_dead_lettered_idx ON deliveries (status) WHERE status = 'dead_lettered';

-- +goose Down
DROP INDEX deliveries_dead_lettered_idx;
