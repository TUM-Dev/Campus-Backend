-- Modify "crontab" table
ALTER TABLE `crontab` MODIFY COLUMN `type` enum('news','mensa','ticketsale','fileDownload','canteenHeadCount','iosNotifications','iosActivityReset','newExamResultsHook','movie','feedbackEmail','dishNameDownload','scrapeStudentClubs','tumonlineStatus','dailyDishDigest','scrapeStudentCouncils','moderationDigest') NULL;
-- Poll every 30 minutes; moderationDigestDue gates delivery to 15:00 Europe/Berlin once per day.
INSERT INTO `crontab` (`interval`, `lastRun`, `type`) SELECT 1800, 0, 'moderationDigest'
WHERE NOT EXISTS (SELECT 1 FROM `crontab` WHERE `type` = 'moderationDigest');
