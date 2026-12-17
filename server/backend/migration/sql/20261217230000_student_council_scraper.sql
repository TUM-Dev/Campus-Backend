-- Modify "crontab" table
ALTER TABLE `crontab` MODIFY COLUMN `type` enum('news','mensa','ticketsale','fileDownload','canteenHeadCount','iosNotifications','iosActivityReset','newExamResultsHook','movie','feedbackEmail','dishNameDownload','scrapeStudentClubs','tumonlineStatus','dailyDishDigest','scrapeStudentCouncils') NULL;
-- Modify "student_councils" table
-- A council can be listed under several collections. Swap the index in one statement, so an interrupted migration can be retried.
ALTER TABLE `student_councils` DROP INDEX `uni_student_councils_link_url`, ADD UNIQUE INDEX `uni_student_councils_link_url` (`language`, `link_url`, `student_council_collection_id`);
-- Scrape the student councils from sv.tum.de every 24h.
INSERT INTO `crontab` (`interval`, `lastRun`, `type`) SELECT 86400, 0, 'scrapeStudentCouncils'
WHERE NOT EXISTS (SELECT 1 FROM `crontab` WHERE `type` = 'scrapeStudentCouncils');
