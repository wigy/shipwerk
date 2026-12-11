-- New installations start with no project. Earlier migrations seeded the
-- example project "Shipwerk" (vision, two milestones, six decisions, its
-- repository); it is removed where it was never used: no agent run, plan,
-- spec, job, work item, question, deployment, release or project setting,
-- and its vision, milestones and decisions unchanged since the seed. A
-- database that used it keeps it. Tests seed it again (Store.SeedExample).
CREATE TEMP TABLE unused_example AS
SELECT p.id FROM projects p
WHERE p.id = 1 AND p.name = 'Shipwerk'
  AND NOT EXISTS (SELECT 1 FROM agent_runs WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM modules WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM module_relations WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM specs WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM jobs WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM work_items WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM questions WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM deploy_targets WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM deployments WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM releases WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM project_checkpoint_overrides WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM workflow_approvals WHERE project_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM documents WHERE project_id = p.id AND updated_at != created_at)
  AND (SELECT COUNT(*) FROM document_revisions r JOIN documents d ON d.id = r.document_id WHERE d.project_id = p.id) <= 1
  AND NOT EXISTS (SELECT 1 FROM milestones WHERE project_id = p.id AND updated_at != created_at)
  AND NOT EXISTS (SELECT 1 FROM decisions WHERE project_id = p.id AND updated_at != created_at)
  AND (SELECT COUNT(*) FROM milestones WHERE project_id = p.id) = 2
  AND (SELECT COUNT(*) FROM decisions WHERE project_id = p.id) = 6;

DELETE FROM document_revisions WHERE document_id IN
    (SELECT id FROM documents WHERE project_id IN (SELECT id FROM unused_example));
DELETE FROM documents WHERE project_id IN (SELECT id FROM unused_example);
DELETE FROM milestones WHERE project_id IN (SELECT id FROM unused_example);
DELETE FROM decisions WHERE project_id IN (SELECT id FROM unused_example);
DELETE FROM repositories WHERE project_id IN (SELECT id FROM unused_example);
DELETE FROM projects WHERE id IN (SELECT id FROM unused_example);
DROP TABLE unused_example;
