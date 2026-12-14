-- Classify the dedicated feeds seeded by restore_tum_news_feed. Source IDs vary by installation.
UPDATE `news_sources`
SET `events_only` = 1
WHERE TRIM(TRAILING '/' FROM `url`) IN (
  'https://www.tum.de/events.rss',
  'https://www.tum.de/en/events.rss',
  'https://www.community.tum.de/en/events',
  'https://chn.tum.de/de/news-events/events',
  'https://chn.tum.de/news-events/events'
);

-- The old importer stored the event start in news.date. Keep the original creation
-- timestamp and downloaded image, then refresh live items to populate end times.
-- Legacy Heilbronn dates represent UTC midnight. Subtract the Berlin offset
-- at midnight, including on the two clock-change Sundays. The MySQL server
-- need not have named time zones installed. EU summer time starts and ends
-- after midnight on the last Sundays in March and October.
INSERT INTO `events` (`title`, `description`, `starts_at`, `date_only`, `published`, `source_id`, `link`, `file`, `created`)
WITH calendar AS (
  SELECT n.*, s.`url` LIKE 'https://chn.tum.de/%' AS heilbronn,
         DATE_ADD(MAKEDATE(YEAR(n.`date`), 1), INTERVAL 3 MONTH) AS april,
         DATE_ADD(MAKEDATE(YEAR(n.`date`), 1), INTERVAL 10 MONTH) AS november
  FROM `news` AS n
  JOIN `news_sources` AS s ON s.`source` = n.`src`
  WHERE s.`events_only` = 1
), offsets AS (
  SELECT calendar.*,
         IF(DATE(`date`) > DATE_SUB(april, INTERVAL (WEEKDAY(april) + 1) DAY)
            AND DATE(`date`) <= DATE_SUB(november, INTERVAL (WEEKDAY(november) + 1) DAY), 2, 1) AS berlin_hours
  FROM calendar
)
SELECT n.`title`, n.`description`,
       IF(n.date_only, DATE_SUB(n.`date`, INTERVAL n.berlin_hours HOUR), n.`date`),
       n.date_only, 1, n.`src`, n.`link`, n.`file`, n.`created`
FROM (
  -- loc=Local stores UTC midnight at 00:00 in the container or 01:00/02:00 in Berlin.
  SELECT offsets.*, heilbronn AND TIME(`date`) IN ('00:00:00', MAKETIME(berlin_hours, 0, 0)) AS date_only
  FROM offsets
) AS n
WHERE NOT EXISTS (
    SELECT 1 FROM `events` AS e WHERE e.`source_id` = n.`src` AND e.`link` = CAST(n.`link` AS BINARY)
  );

DELETE n FROM `news` AS n
JOIN `events` AS e ON e.`source_id` = n.`src` AND e.`link` = CAST(n.`link` AS BINARY);

UPDATE `crontab` AS c
JOIN `news_sources` AS s ON s.`source` = c.`id`
SET c.`lastRun` = 0
WHERE c.`type` = 'news' AND c.`interval` > 0 AND s.`events_only` = 1;
