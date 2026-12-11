-- Releases: a version tag on the commit that passed QA, pushed to the
-- repository and deployed to production (when the project has a production
-- target). Versions are semver: the major number counts the project's done
-- milestones; features bump the minor number, fixes the patch number.
CREATE TABLE releases (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    version       TEXT    NOT NULL,          -- vX.Y.Z
    major         INTEGER NOT NULL,
    minor         INTEGER NOT NULL,
    patch         INTEGER NOT NULL,
    repository    TEXT    NOT NULL,
    commit_sha    TEXT    NOT NULL,
    reason        TEXT    NOT NULL DEFAULT '', -- why this version number
    error         TEXT    NOT NULL DEFAULT '', -- tagging failed
    deployment_id INTEGER REFERENCES deployments(id),
    created_by    INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (project_id, version)
);

-- The work items a release ships.
CREATE TABLE release_items (
    release_id   INTEGER NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    work_item_id INTEGER NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    PRIMARY KEY (release_id, work_item_id)
);
CREATE INDEX release_items_item ON release_items (work_item_id);

-- What a deployment calls the build: a release version, or a release
-- candidate (vX.Y.Z-rc.N+commit) for builds deployed before release.
ALTER TABLE deployments ADD COLUMN version TEXT NOT NULL DEFAULT '';
