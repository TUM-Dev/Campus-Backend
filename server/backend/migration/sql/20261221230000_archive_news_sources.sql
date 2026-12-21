-- Modify "news_sources" table
ALTER TABLE `news_sources` ADD COLUMN `archived` bool NOT NULL DEFAULT 0;
