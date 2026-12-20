-- MySQL can commit DDL before the migration ID is recorded; guard each change for safe replay.
SET @admin_users_email_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'admin_users' AND COLUMN_NAME = 'email'
    ),
    'SELECT 1',
    'ALTER TABLE `admin_users` ADD COLUMN `email` varchar(255) NOT NULL DEFAULT ""'
  )
);
PREPARE admin_users_email_stmt FROM @admin_users_email_alter;
EXECUTE admin_users_email_stmt;
DEALLOCATE PREPARE admin_users_email_stmt;

SET @admin_users_digest_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'admin_users' AND COLUMN_NAME = 'notify_moderation_digest'
    ),
    'SELECT 1',
    'ALTER TABLE `admin_users` ADD COLUMN `notify_moderation_digest` bool NOT NULL DEFAULT 1'
  )
);
PREPARE admin_users_digest_stmt FROM @admin_users_digest_alter;
EXECUTE admin_users_digest_stmt;
DEALLOCATE PREPARE admin_users_digest_stmt;

-- Create "club_accounts" table
CREATE TABLE IF NOT EXISTS `club_accounts` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(255) NOT NULL,
  `added_by` varchar(255) NOT NULL DEFAULT "",
  `created_at` datetime(6) NOT NULL,
  PRIMARY KEY (`id`),
  UNIQUE INDEX `idx_club_accounts_name` (`name`)
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- Create "club_members" table
CREATE TABLE IF NOT EXISTS `club_members` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `club_id` bigint unsigned NOT NULL,
  `subject` varchar(255) NOT NULL COLLATE utf8mb4_bin,
  `display_name` varchar(255) NOT NULL DEFAULT "",
  `added_by` varchar(255) NOT NULL DEFAULT "",
  `created_at` datetime(6) NOT NULL,
  `last_login_at` datetime(6) NULL,
  PRIMARY KEY (`id`),
  INDEX `idx_club_members_subject` (`subject`),
  UNIQUE INDEX `uni_club_member_subject` (`club_id`, `subject`),
  CONSTRAINT `fk_club_members_club` FOREIGN KEY (`club_id`) REFERENCES `club_accounts` (`id`) ON UPDATE CASCADE ON DELETE CASCADE
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- Create "club_news_sources" table
CREATE TABLE IF NOT EXISTS `club_news_sources` (
  `club_id` bigint unsigned NOT NULL,
  `source_id` bigint NOT NULL,
  PRIMARY KEY (`club_id`, `source_id`),
  UNIQUE INDEX `idx_club_news_sources_source_id` (`source_id`),
  CONSTRAINT `fk_club_news_sources_club` FOREIGN KEY (`club_id`) REFERENCES `club_accounts` (`id`) ON UPDATE CASCADE ON DELETE CASCADE,
  CONSTRAINT `fk_club_news_sources_source` FOREIGN KEY (`source_id`) REFERENCES `news_sources` (`source`) ON UPDATE CASCADE ON DELETE CASCADE
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- Modify "events" table
SET @events_club_id_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.COLUMNS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'events' AND COLUMN_NAME = 'club_id'
    ),
    'SELECT 1',
    'ALTER TABLE `events` ADD COLUMN `club_id` bigint unsigned NULL'
  )
);
PREPARE events_club_id_stmt FROM @events_club_id_alter;
EXECUTE events_club_id_stmt;
DEALLOCATE PREPARE events_club_id_stmt;

SET @events_club_idx_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.STATISTICS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'events' AND INDEX_NAME = 'idx_events_club_id'
    ),
    'SELECT 1',
    'ALTER TABLE `events` ADD INDEX `idx_events_club_id` (`club_id`)'
  )
);
PREPARE events_club_idx_stmt FROM @events_club_idx_alter;
EXECUTE events_club_idx_stmt;
DEALLOCATE PREPARE events_club_idx_stmt;

SET @events_club_fk_alter = (
  SELECT IF(
    EXISTS(
      SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
      WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'events' AND CONSTRAINT_NAME = 'fk_events_club' AND CONSTRAINT_TYPE = 'FOREIGN KEY'
    ),
    'SELECT 1',
    'ALTER TABLE `events` ADD CONSTRAINT `fk_events_club` FOREIGN KEY (`club_id`) REFERENCES `club_accounts` (`id`) ON UPDATE CASCADE ON DELETE SET NULL'
  )
);
PREPARE events_club_fk_stmt FROM @events_club_fk_alter;
EXECUTE events_club_fk_stmt;
DEALLOCATE PREPARE events_club_fk_stmt;

-- Create "moderation_requests" table
CREATE TABLE IF NOT EXISTS `moderation_requests` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `club_id` bigint unsigned NOT NULL,
  `kind` enum('event_create','event_update','feed_create','feed_update') NOT NULL,
  `status` enum('draft','pending','approved','rejected','withdrawn') NOT NULL,
  `target_event_id` bigint NULL,
  `target_source_id` bigint NULL,
  `target_revision` varchar(64) NOT NULL DEFAULT "",
  `payload` mediumtext NOT NULL,
  `submitted_by` varchar(255) NOT NULL DEFAULT "",
  `submitted_at` datetime(6) NULL,
  `reviewed_by` varchar(255) NOT NULL DEFAULT "",
  `reviewed_at` datetime(6) NULL,
  `review_note` text NOT NULL,
  `notified_at` datetime(6) NULL,
  `created_at` datetime(6) NOT NULL,
  `updated_at` datetime(6) NOT NULL,
  PRIMARY KEY (`id`),
  INDEX `idx_moderation_requests_club_id` (`club_id`),
  INDEX `idx_moderation_requests_target_event_id` (`target_event_id`),
  INDEX `idx_moderation_requests_target_source_id` (`target_source_id`),
  INDEX `idx_moderation_status_notified` (`status`, `notified_at`),
  CONSTRAINT `fk_moderation_requests_club` FOREIGN KEY (`club_id`) REFERENCES `club_accounts` (`id`) ON UPDATE CASCADE ON DELETE CASCADE,
  CONSTRAINT `fk_moderation_requests_target_event` FOREIGN KEY (`target_event_id`) REFERENCES `events` (`id`) ON UPDATE CASCADE ON DELETE SET NULL,
  CONSTRAINT `fk_moderation_requests_target_source` FOREIGN KEY (`target_source_id`) REFERENCES `news_sources` (`source`) ON UPDATE CASCADE ON DELETE SET NULL
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;
