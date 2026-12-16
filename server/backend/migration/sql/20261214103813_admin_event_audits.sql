-- Modify "admin_audits" table
ALTER TABLE `admin_audits` MODIFY COLUMN `source_id` bigint NULL, ADD COLUMN `event_id` bigint NULL AFTER `source_id`;
