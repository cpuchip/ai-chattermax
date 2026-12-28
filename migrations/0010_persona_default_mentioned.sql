-- Default newly created personas to responding only when addressed (by @name,
-- reply, or direct message). Existing personas keep their current setting.
-- Reversible: ALTER TABLE personas ALTER COLUMN respond_policy SET DEFAULT 'all';
ALTER TABLE personas ALTER COLUMN respond_policy SET DEFAULT 'mentioned';
