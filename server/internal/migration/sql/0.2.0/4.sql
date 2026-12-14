CREATE TABLE `alarms` (`id` integer PRIMARY KEY AUTOINCREMENT,`person_id` integer NOT NULL,`trigger_at` datetime NOT NULL,`reminder` text NOT NULL,`status` integer NOT NULL DEFAULT 0,`created_at` datetime NOT NULL,`updated_at` datetime NOT NULL);
CREATE INDEX `idx_alarm_person_status` ON `alarms`(`person_id`,`status`);
CREATE INDEX `idx_alarm_trigger` ON `alarms`(`trigger_at`);
