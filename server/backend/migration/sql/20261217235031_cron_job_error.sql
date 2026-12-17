-- Store the error of each cron job's latest failed run for the admin status page.
-- Legacy migration 20210709193000 auto-migrates the current Crontab model, so the column may already exist.
SET @cron_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'crontab' AND COLUMN_NAME = 'last_error'
    ),
    'SELECT 1',
    'ALTER TABLE `crontab` ADD COLUMN `last_error` varchar(500) NULL'
  )
);
PREPARE cron_stmt FROM @cron_alter;
EXECUTE cron_stmt;
DEALLOCATE PREPARE cron_stmt;
