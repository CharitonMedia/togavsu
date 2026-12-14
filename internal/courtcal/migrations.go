package courtcal

import (
	"embed"

	"github.com/CharitonMedia/togavsu/internal/db"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrations returns the court calendar migrations (2410-2419).
func Migrations() ([]db.Migration, error) { return db.LoadFS(migrationFS) }
