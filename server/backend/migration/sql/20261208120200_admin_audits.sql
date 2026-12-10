-- Create "admin_audits" table
CREATE TABLE IF NOT EXISTS `admin_audits` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `created_at` datetime(6) NOT NULL,
  `subject` varchar(255) NOT NULL,
  `action` varchar(32) NOT NULL,
  `source_id` bigint NOT NULL,
  `details` mediumtext NOT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;
