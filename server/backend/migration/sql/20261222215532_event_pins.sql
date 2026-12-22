-- Modify "events" table
ALTER TABLE `events` ADD COLUMN `latitude` double NULL AFTER `organizer_en`, ADD COLUMN `longitude` double NULL AFTER `latitude`;
