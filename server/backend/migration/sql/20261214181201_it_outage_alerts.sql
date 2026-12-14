-- MySQL can commit DDL before the migration ID is recorded. Guard each atomic ALTER on replay.
SET @alert_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'push_preferences' AND COLUMN_NAME = 'notify_it_recovery'
    ),
    'SELECT 1',
    'ALTER TABLE `push_preferences` ADD COLUMN `notify_it_recovery` bool NOT NULL DEFAULT 0 AFTER `notify_it_status`'
  )
);
PREPARE alert_stmt FROM @alert_alter;
EXECUTE alert_stmt;
DEALLOCATE PREPARE alert_stmt;
SET @alert_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'service_status_states' AND COLUMN_NAME = 'outage_started_at'
    ),
    'SELECT 1',
    'ALTER TABLE `service_status_states` ADD COLUMN `outage_started_at` timestamp NULL AFTER `message_en`, ADD COLUMN `outage_confirmed` bool NOT NULL DEFAULT 0 AFTER `outage_started_at`'
  )
);
PREPARE alert_stmt FROM @alert_alter;
EXECUTE alert_stmt;
DEALLOCATE PREPARE alert_stmt;
