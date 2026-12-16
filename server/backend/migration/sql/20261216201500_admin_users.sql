-- Create "admin_users" table
CREATE TABLE `admin_users` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `subject` varchar(255) NOT NULL COLLATE utf8mb4_bin,
  `display_name` varchar(255) NOT NULL DEFAULT "",
  `added_by` varchar(255) NOT NULL DEFAULT "",
  `created_at` datetime(6) NOT NULL,
  `last_login_at` datetime(6) NULL,
  PRIMARY KEY (`id`),
  UNIQUE INDEX `idx_admin_users_subject` (`subject`)
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;
