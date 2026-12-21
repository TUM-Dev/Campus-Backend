-- Create "club_directory_links" table
CREATE TABLE `club_directory_links` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `club_id` bigint unsigned NOT NULL,
  `directory_kind` enum('club','council') NOT NULL,
  `match_type` enum('url','name') NOT NULL,
  `match_key` varchar(255) NOT NULL COLLATE utf8mb4_bin,
  `display_name` varchar(255) NOT NULL DEFAULT "",
  `created_at` datetime(6) NOT NULL,
  PRIMARY KEY (`id`),
  INDEX `idx_club_directory_links_club_id` (`club_id`),
  UNIQUE INDEX `uni_club_directory_target` (`directory_kind`, `match_type`, `match_key`),
  CONSTRAINT `fk_club_directory_links_club` FOREIGN KEY (`club_id`) REFERENCES `club_accounts` (`id`) ON UPDATE CASCADE ON DELETE CASCADE
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;
