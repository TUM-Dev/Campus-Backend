-- Sessions last at most an hour; MySQL would convert the old DATETIME values to YYYYMMDDhhmmss numbers, which never expire as Unix seconds.
DELETE FROM `admin_sessions`;
-- Modify "admin_sessions" table
ALTER TABLE `admin_sessions` MODIFY COLUMN `expires_at` bigint NOT NULL;
