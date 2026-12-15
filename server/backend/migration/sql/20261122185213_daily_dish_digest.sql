-- Modify "crontab" table
ALTER TABLE `crontab` MODIFY COLUMN `type` enum('news','mensa','ticketsale','fileDownload','canteenHeadCount','iosNotifications','iosActivityReset','newExamResultsHook','movie','feedbackEmail','dishNameDownload','scrapeStudentClubs','tumonlineStatus','dailyDishDigest') NULL;
-- Schedule the Berlin-time dish digest.
INSERT INTO `crontab` (`interval`, `lastRun`, `type`) SELECT 60, 0, 'dailyDishDigest'
WHERE NOT EXISTS (SELECT 1 FROM `crontab` WHERE `type` = 'dailyDishDigest');
