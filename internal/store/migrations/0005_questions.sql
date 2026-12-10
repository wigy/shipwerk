-- Questions are not only for planning: other work (e.g. maintenance) will ask
-- them too. topic says which work a question belongs to.
ALTER TABLE planning_questions RENAME TO questions;
ALTER TABLE questions ADD COLUMN topic TEXT NOT NULL DEFAULT 'planning';
DROP INDEX planning_questions_project;
CREATE INDEX questions_project_topic ON questions(project_id, topic, id);
