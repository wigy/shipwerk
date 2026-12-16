package store

import (
	"context"
	"database/sql"
)

// completeModule turns the module of a spec that was just implemented or
// rejected complete, when nothing is left to do for it: it has an
// implemented spec of its own (a work item's doesn't count), no spec waits
// for approval or coding, the spec writer has no open questions about it and
// isn't working on it. Callers check the "module_complete" checkpoint first.
//
// It looks only at these moments, so a module a person set back stays so
// until its next spec, and answering a question (saved while typing) doesn't
// complete a module whose spec writer has yet to read the answer.
func completeModule(ctx context.Context, tx *sql.Tx, projectID, specID, actorID int64) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE modules SET status = 'complete', updated_by = ?, updated_at = `+isoNow+`
		WHERE project_id = ? AND key = (SELECT module_key FROM specs WHERE id = ?) AND status != 'complete'
		  AND EXISTS (SELECT 1 FROM specs s WHERE s.project_id = modules.project_id AND s.module_key = modules.key
		              AND s.work_item_id IS NULL AND s.implemented_at IS NOT NULL)
		  AND NOT EXISTS (SELECT 1 FROM specs s WHERE s.project_id = modules.project_id AND s.module_key = modules.key
		                  AND s.status != 'rejected' AND s.implemented_at IS NULL)
		  AND NOT EXISTS (SELECT 1 FROM questions q WHERE q.project_id = modules.project_id AND q.source_kind = 'module'
		                  AND q.source_ref = modules.key AND trim(q.answer) = '')
		  AND NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.module_id = modules.id AND r.status = 'running')`,
		actorID, projectID, specID)
	return err
}
