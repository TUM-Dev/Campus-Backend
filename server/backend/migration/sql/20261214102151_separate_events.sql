-- MySQL can commit the DDL before the migration ID is recorded.
SET @events_only_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'news_sources' AND COLUMN_NAME = 'events_only'
    ),
    'SELECT 1',
    'ALTER TABLE `news_sources` ADD COLUMN `events_only` bool NOT NULL DEFAULT 0'
  )
);
PREPARE events_only_stmt FROM @events_only_alter;
EXECUTE events_only_stmt;
DEALLOCATE PREPARE events_only_stmt;

-- Create "events" table
CREATE TABLE IF NOT EXISTS `events` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `title` text NOT NULL,
  `description` text NOT NULL,
  `starts_at` datetime NOT NULL,
  `ends_at` datetime NULL,
  `date_only` bool NOT NULL DEFAULT 0,
  `location` text NULL,
  `organizer` text NULL,
  `published` bool NOT NULL DEFAULT 0,
  `source_id` bigint NULL,
  `link` varchar(512) NULL COLLATE utf8mb4_bin,
  `file` bigint NULL,
  `created` timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  INDEX `idx_events_file` (`file`),
  INDEX `idx_events_published_start` (`published`, `starts_at`),
  UNIQUE INDEX `uni_events_source_link` (`source_id`, `link`),
  CONSTRAINT `fk_events_file` FOREIGN KEY (`file`) REFERENCES `files` (`file`) ON UPDATE CASCADE ON DELETE SET NULL,
  CONSTRAINT `fk_events_source` FOREIGN KEY (`source_id`) REFERENCES `news_sources` (`source`) ON UPDATE CASCADE ON DELETE RESTRICT
) CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;
