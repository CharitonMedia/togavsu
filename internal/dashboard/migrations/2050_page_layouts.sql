-- +goose Up
-- Layouts on every page, not only home: the firm owner asked for per-page layouts and
-- saved setups on each page, which widens PRD 8.6. Each saved and working layout belongs
-- to one page. Existing rows are the home screen's, so they take page 'home' and keep
-- their names, slots, default and widgets. The cap, name and default rules are now per
-- user and page. Version 2050 sits in its own page-layouts range (2050-2099), not the ui range
-- (900-999): every core package shares one migration ledger, installs have already
-- applied 1901-1905 and 1990, and goose refuses a lower version arriving after them.
ALTER TABLE home_layouts ADD COLUMN page TEXT NOT NULL DEFAULT 'home';
ALTER TABLE home_layouts DROP CONSTRAINT home_layouts_user_id_slot_key;
ALTER TABLE home_layouts DROP CONSTRAINT home_layouts_user_id_name_key;
ALTER TABLE home_layouts ADD CONSTRAINT home_layouts_user_page_slot_key UNIQUE (user_id, page, slot);
ALTER TABLE home_layouts ADD CONSTRAINT home_layouts_user_page_name_key UNIQUE (user_id, page, name);
DROP INDEX home_layouts_one_default;
CREATE UNIQUE INDEX home_layouts_one_default ON home_layouts (user_id, page) WHERE is_default = 1;

ALTER TABLE home_working_layouts ADD COLUMN page TEXT NOT NULL DEFAULT 'home';
ALTER TABLE home_working_layouts DROP CONSTRAINT home_working_layouts_pkey;
ALTER TABLE home_working_layouts ADD PRIMARY KEY (user_id, page);

-- +goose Down
DELETE FROM home_working_layouts WHERE page <> 'home';
ALTER TABLE home_working_layouts DROP CONSTRAINT home_working_layouts_pkey;
ALTER TABLE home_working_layouts ADD PRIMARY KEY (user_id);
ALTER TABLE home_working_layouts DROP COLUMN page;

DELETE FROM home_layouts WHERE page <> 'home';
DROP INDEX home_layouts_one_default;
CREATE UNIQUE INDEX home_layouts_one_default ON home_layouts (user_id) WHERE is_default = 1;
ALTER TABLE home_layouts DROP CONSTRAINT home_layouts_user_page_name_key;
ALTER TABLE home_layouts DROP CONSTRAINT home_layouts_user_page_slot_key;
ALTER TABLE home_layouts ADD CONSTRAINT home_layouts_user_id_name_key UNIQUE (user_id, name);
ALTER TABLE home_layouts ADD CONSTRAINT home_layouts_user_id_slot_key UNIQUE (user_id, slot);
ALTER TABLE home_layouts DROP COLUMN page;
