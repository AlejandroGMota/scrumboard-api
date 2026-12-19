-- Create "card_revisions" table
CREATE TABLE `card_revisions` (
  `card_id` text NOT NULL,
  `version` integer NOT NULL,
  `title` text NOT NULL,
  `description` text NOT NULL,
  `label` text NOT NULL DEFAULT '',
  `author` text NOT NULL DEFAULT '',
  `op` text NOT NULL,
  `created_at` text NOT NULL,
  PRIMARY KEY (`card_id`, `version`),
  CONSTRAINT `0` FOREIGN KEY (`card_id`) REFERENCES `cards` (`id`) ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Cards that existed before the history did get it from here: one "import"
-- version each, with what they hold today, so the first edit after this
-- migration can still be reverted. Added by hand after `atlas migrate diff`,
-- which only writes DDL; atlas.sum was recomputed with `make migrate-hash`.
INSERT INTO `card_revisions` (`card_id`, `version`, `title`, `description`, `label`, `author`, `op`, `created_at`)
SELECT `id`, 1, `title`, `description`, `label`, 'migración', 'import', `updated_at` FROM `cards`;
