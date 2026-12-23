-- The ticketsale job has no handler, so its crontab row never runs.
DELETE FROM `crontab` WHERE `type` = 'ticketsale';
