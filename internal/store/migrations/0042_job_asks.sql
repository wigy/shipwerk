-- Whether a waiting job waits for a person's planned step (confirm, review,
-- deploy, test) rather than for one to fix a problem: pages show it as a
-- request, not a warning.
ALTER TABLE jobs ADD COLUMN asks INTEGER NOT NULL DEFAULT 0;

-- Jobs already waiting for such a step, by the wording of their reason.
UPDATE jobs SET asks = 1 WHERE status = 'waiting' AND (
    (reason LIKE 'Deployed %' AND reason LIKE '%Test it by the spec''s testing steps%')
    OR reason LIKE 'Ready for testing: deploy %'
    OR reason LIKE 'Ready to merge pull request #%'
    OR reason LIKE 'Ready to push %'
    OR reason LIKE 'Waiting for a person to review %'
    OR (reason LIKE 'The review agent %' AND reason LIKE '%Read the review, then accept the change or send it back.'));
