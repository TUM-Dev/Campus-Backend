-- Create "admin_sessions" table
CREATE TABLE IF NOT EXISTS `admin_sessions` (
  `token_hash` char(64) NOT NULL,
  `issuer` varchar(255) NOT NULL,
  `subject` varchar(255) NOT NULL,
  `csrf_token` char(64) NOT NULL,
  `expires_at` bigint NOT NULL,
  PRIMARY KEY (`token_hash`),
  INDEX `idx_admin_sessions_expires_at` (`expires_at`)
) ENGINE=InnoDB CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci;
