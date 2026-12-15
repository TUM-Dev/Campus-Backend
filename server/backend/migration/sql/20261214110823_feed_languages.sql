-- Modify "news_sources" table
ALTER TABLE `news_sources` ADD COLUMN `language` enum('German','English','Mixed') NOT NULL DEFAULT "Mixed" AFTER `events_only`, ADD COLUMN `feed_group` varchar(64) NULL, ADD UNIQUE INDEX `uni_feed_group_language` (`feed_group`, `language`);

-- Match the configured URLs, since source IDs vary by installation.
-- If an installation has duplicate URLs, associate only the oldest source.
UPDATE news_sources AS s
JOIN (
  SELECT MIN(source) AS source_id, TRIM(TRAILING '/' FROM url) AS feed_url
  FROM news_sources
  GROUP BY TRIM(TRAILING '/' FROM url)
) AS existing ON existing.source_id = s.source
JOIN (
  SELECT 'https://www.tum.de/news.rss' AS feed_url, 'German' AS lang, 'tum-news' AS group_name
  UNION ALL SELECT 'https://www.tum.de/en/news.rss', 'English', 'tum-news'
  UNION ALL SELECT 'https://www.tum.de/events.rss', 'German', 'tum-events'
  UNION ALL SELECT 'https://www.tum.de/en/events.rss', 'English', 'tum-events'
  UNION ALL SELECT 'https://www.community.tum.de/en/events', 'English', NULL
  UNION ALL SELECT 'https://www.sv.tum.de/sv/nachrichtenarchiv/rss.xml', 'German', 'sv-news'
  UNION ALL SELECT 'https://www.sv.tum.de/en/sv/news-archive/rss.xml', 'English', 'sv-news'
  UNION ALL SELECT 'https://chn.tum.de/de/news-events/events', 'German', 'heilbronn-events'
  UNION ALL SELECT 'https://chn.tum.de/news-events/events', 'English', 'heilbronn-events'
  UNION ALL SELECT 'https://chn.tum.de/de/news-events/newsroom', 'German', 'heilbronn-news'
  UNION ALL SELECT 'https://chn.tum.de/news-events/newsroom', 'English', 'heilbronn-news'
  UNION ALL SELECT 'https://www.cit.tum.de/cit/aktuelles/rss.xml', 'German', 'cit-news'
  UNION ALL SELECT 'https://www.cit.tum.de/en/cit/news/rss.xml', 'English', 'cit-news'
  UNION ALL SELECT 'https://www.nat.tum.de/nat/aktuelles/rss.xml', 'German', NULL
  UNION ALL SELECT 'https://www.ls.tum.de/ls/aktuelles/rss.xml', 'German', NULL
) AS known ON known.feed_url = existing.feed_url
SET s.language = known.lang, s.feed_group = known.group_name;
