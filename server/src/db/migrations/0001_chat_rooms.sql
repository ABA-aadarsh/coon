CREATE TABLE `chat_room_members` (
	`room_id` text NOT NULL,
	`user_id` text NOT NULL,
	`added_by` text NOT NULL,
	`added_at` integer NOT NULL
);
--> statement-breakpoint
CREATE UNIQUE INDEX `chat_room_members_room_id_user_id_unique` ON `chat_room_members` (`room_id`,`user_id`);--> statement-breakpoint
CREATE INDEX `chat_room_members_user_id_room_id_idx` ON `chat_room_members` (`user_id`,`room_id`);--> statement-breakpoint
CREATE TABLE `chat_rooms` (
	`id` text PRIMARY KEY NOT NULL,
	`creator_id` text NOT NULL,
	`status` text NOT NULL,
	`created_at` integer NOT NULL,
	`expires_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX `chat_rooms_status_expires_at_idx` ON `chat_rooms` (`status`,`expires_at`);--> statement-breakpoint
CREATE INDEX `chat_rooms_expires_at_idx` ON `chat_rooms` (`expires_at`);--> statement-breakpoint
CREATE INDEX `chat_rooms_creator_id_idx` ON `chat_rooms` (`creator_id`);--> statement-breakpoint
UPDATE `server_meta` SET `schema_version` = 2 WHERE `id` = 1;