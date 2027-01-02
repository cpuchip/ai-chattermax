-- Link task_asked notifications to their task so finishing or deleting a task
-- clears its bell line. Additive and reversible.
-- Reversible:
--   DROP INDEX IF EXISTS ix_notifications_task_id;
--   ALTER TABLE notifications DROP COLUMN IF EXISTS task_id;

ALTER TABLE notifications
  ADD COLUMN IF NOT EXISTS task_id uuid REFERENCES tasks(id) ON DELETE CASCADE;

CREATE INDEX IF NOT EXISTS ix_notifications_task_id
  ON notifications (task_id)
  WHERE task_id IS NOT NULL;
