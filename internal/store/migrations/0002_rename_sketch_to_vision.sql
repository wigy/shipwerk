-- The single document defining the overall view of a project is its "vision".
-- Documents stay unique per (project, context), so each project has one vision.
UPDATE document_contexts
SET name = 'vision',
    description = 'Overall view of the project: what it is, who it is for and where it is headed'
WHERE name = 'sketch';
