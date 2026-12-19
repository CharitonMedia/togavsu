-- +goose Up
-- Role starting layouts for pages other than home. Home stays in role_layouts, whose
-- primary key is still (role). A core that has not restarted keeps reading home with
-- SELECT widgets, updated_at, updated_by FROM role_layouts WHERE role = $1 and writing
-- INSERT ... ON CONFLICT (role). Version 2420 is above the migration head on main
-- (2412). 2051 cannot ship: goose refuses a version below one an install has already
-- applied. 2413-2419 are the court-calendaring range. This version continues
-- page-layouts at 2420-2429.
CREATE TABLE role_page_layouts (
  role TEXT NOT NULL CHECK (role IN ('admin', 'attorney', 'staff', 'accountant', 'client')),
  page TEXT NOT NULL CHECK (page <> '' AND page <> 'home'),
  updated_at BIGINT NOT NULL,
  updated_by TEXT NOT NULL,
  widgets TEXT NOT NULL,
  PRIMARY KEY (role, page)
);

-- +goose Down
DROP TABLE role_page_layouts;
