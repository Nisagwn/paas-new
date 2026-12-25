-- Usage of deleted projects. Plan limits count deployments (per day) and
-- build time (per month) from the deployments table, whose rows go with
-- their project; the totals move here first (store.DeleteAppRows).
CREATE TABLE team_deleted_usage (
    team_id       BIGINT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    day           DATE NOT NULL,
    deployments   INT NOT NULL,
    build_seconds BIGINT NOT NULL,
    PRIMARY KEY (team_id, day)
);

-- Log retention (store.PruneLogs) looks for deployments by finish time.
CREATE INDEX deployments_finished_idx ON deployments (finished_at) WHERE finished_at IS NOT NULL;
