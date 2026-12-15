-- Modify "events" table
ALTER TABLE `events` ADD COLUMN `title_en` text NULL AFTER `file`, ADD COLUMN `description_en` text NULL AFTER `title_en`, ADD COLUMN `location_en` text NULL AFTER `description_en`, ADD COLUMN `organizer_en` text NULL AFTER `location_en`, ADD COLUMN `link_en` varchar(512) NULL AFTER `organizer_en`;
