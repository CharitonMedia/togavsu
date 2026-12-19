-- +goose Up
-- Role starting layouts on every page, not only home: the firm owner asked that each
-- person can arrange every screen, and an admin can set the arrangement each role starts
-- from on any page that keeps layouts. Existing rows are home's, so they take page 'home'
-- and keep their widgets. Version 2051 is in the page-layouts range (2050-2099); see
-- 2050_page_layouts.sql for why that range sits above the later ranges.
ALTER TABLE role_layouts ADD COLUMN page TEXT NOT NULL DEFAULT 'home';
ALTER TABLE role_layouts DROP CONSTRAINT role_layouts_pkey;
ALTER TABLE role_layouts ADD PRIMARY KEY (role, page);

-- +goose Down
DELETE FROM role_layouts WHERE page <> 'home';
ALTER TABLE role_layouts DROP CONSTRAINT role_layouts_pkey;
ALTER TABLE role_layouts ADD PRIMARY KEY (role);
ALTER TABLE role_layouts DROP COLUMN page;
