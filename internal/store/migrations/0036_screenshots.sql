-- Screenshots the QA agent took during a run: evidence shown with its
-- verdict. They are dropped after a while (store.ScreenshotDays).
CREATE TABLE run_screenshots (
    id         INTEGER PRIMARY KEY,
    run_id     INTEGER NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
    name       TEXT    NOT NULL, -- the file name the agent gave it
    media_type TEXT    NOT NULL,
    data       BLOB    NOT NULL,
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX run_screenshots_run ON run_screenshots (run_id);
CREATE INDEX run_screenshots_created ON run_screenshots (created_at);
