-- Store each cron job's latest result so the admin status page survives restarts and shows other replicas' runs.
-- Legacy migration 20210709193000 auto-migrates the current Crontab model, so the columns may already exist.
SET @cron_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'crontab' AND COLUMN_NAME = 'last_finished'
    ),
    'SELECT 1',
    'ALTER TABLE `crontab` ADD COLUMN `last_finished` bigint NULL AFTER `id`, ADD COLUMN `last_result` enum(''succeeded'',''failed'') NULL AFTER `last_finished`, ADD COLUMN `last_success` bigint NULL'
  )
);
PREPARE cron_stmt FROM @cron_alter;
EXECUTE cron_stmt;
DEALLOCATE PREPARE cron_stmt;
