-- MySQL can commit DDL before the migration ID is recorded; guard each change for safe replay.
SET @events_newsspread_id_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'events' AND COLUMN_NAME = 'newsspread_id'
    ),
    'SELECT 1',
    'ALTER TABLE `events` ADD COLUMN `newsspread_id` bigint NULL'
  )
);
PREPARE events_newsspread_id_stmt FROM @events_newsspread_id_alter;
EXECUTE events_newsspread_id_stmt;
DEALLOCATE PREPARE events_newsspread_id_stmt;

SET @events_newsspread_url_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'events' AND COLUMN_NAME = 'newsspread_url'
    ),
    'SELECT 1',
    'ALTER TABLE `events` ADD COLUMN `newsspread_url` varchar(512) NULL'
  )
);
PREPARE events_newsspread_url_stmt FROM @events_newsspread_url_alter;
EXECUTE events_newsspread_url_stmt;
DEALLOCATE PREPARE events_newsspread_url_stmt;
