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
INSERT INTO `events` (`title`, `description`, `starts_at`, `date_only`, `published`, `source_id`, `link`, `file`, `created`)
SELECT n.`title`, n.`description`, n.`date`, s.`url` LIKE 'https://chn.tum.de/%', 1, n.`src`, n.`link`, n.`file`, n.`created`
FROM `news` AS n
JOIN `news_sources` AS s ON s.`source` = n.`src`
WHERE s.`events_only` = 1
  AND NOT EXISTS (
    SELECT 1 FROM `events` AS e WHERE e.`source_id` = n.`src` AND e.`link` = n.`link`
  );

DELETE n FROM `news` AS n
JOIN `events` AS e ON e.`source_id` = n.`src` AND e.`link` = n.`link`;

UPDATE `crontab` AS c
JOIN `news_sources` AS s ON s.`source` = c.`id`
SET c.`lastRun` = 0
WHERE c.`type` = 'news' AND c.`interval` > 0 AND s.`events_only` = 1;
