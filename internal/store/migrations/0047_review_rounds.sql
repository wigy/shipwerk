-- The review agent may send work back up to 100 times (was 10), by default
-- 10 (was 2). An agent still on the old default moves to the new one. The
-- column is made again, because its CHECK can't be changed.
ALTER TABLE agents ADD COLUMN review_limit INTEGER NOT NULL DEFAULT 10 CHECK (review_limit BETWEEN 0 AND 100);
UPDATE agents SET review_limit = CASE review_rounds WHEN 2 THEN 10 ELSE review_rounds END;
ALTER TABLE agents DROP COLUMN review_rounds;
ALTER TABLE agents RENAME COLUMN review_limit TO review_rounds;
