-- Modify "events" table
ALTER TABLE `events` ADD COLUMN `image_author` text NULL AFTER `file`, ADD COLUMN `image_focus` smallint NULL AFTER `image_author`;
