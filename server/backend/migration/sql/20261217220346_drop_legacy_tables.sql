-- Modify "devices" table
ALTER TABLE `devices` DROP COLUMN `member`, DROP FOREIGN KEY `devices_ibfk_1`;
-- Modify "question2answer" table
ALTER TABLE `question2answer` DROP FOREIGN KEY `question2answer_member_member_fk`;
-- Drop "barrierFree_moreInfo" table
DROP TABLE `barrierFree_moreInfo`;
-- Drop "barrierFree_persons" table
DROP TABLE `barrierFree_persons`;
-- Drop "device2stats" table
DROP TABLE `device2stats`;
-- Drop "log" table
DROP TABLE `log`;
-- Drop "mensaplan_mensa" table
DROP TABLE `mensaplan_mensa`;
-- Drop "mensaprices" table
DROP TABLE `mensaprices`;
-- Drop "reports" table
DROP TABLE `reports`;
-- Drop "sessions" table
DROP TABLE `sessions`;
-- Drop "actions" table
DROP TABLE `actions`;
-- Drop "dish2dishflags" table
DROP TABLE `dish2dishflags`;
-- Drop "dishflags" table
DROP TABLE `dishflags`;
-- Drop "member" table
DROP TABLE `member`;
-- Drop "dish2mensa" table
DROP TABLE `dish2mensa`;
-- Drop "mensa" table
DROP TABLE `mensa`;
-- Drop "menu" table
DROP TABLE `menu`;
-- Drop "modules" table
DROP TABLE `modules`;
-- Drop "roles2rights" table
DROP TABLE `roles2rights`;
-- Drop "rights" table
DROP TABLE `rights`;
-- Drop "users2roles" table
DROP TABLE `users2roles`;
-- Drop "roles" table
DROP TABLE `roles`;
-- Drop "recover" table
DROP TABLE `recover`;
-- Drop "users2info" table
DROP TABLE `users2info`;
-- Drop "users" table
DROP TABLE `users`;
