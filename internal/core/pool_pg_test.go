package core

import (
	"context"
	"database/sql"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// The core keeps the connections a busy moment opened for the next one. When it closed all
// but 2, steady load opened thousands a second, ran the machine out of ports, and the health
// check answered 503 while the database was fine.
func TestPGCoreKeepsItsDatabaseConnections(t *testing.T) {
	dsn := testDSN(t)
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn), NoBackground: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	busy := make([]*sql.Conn, domain.DatabaseIdleConns)
	for i := range busy {
		if busy[i], err = app.Pool.Conn(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range busy {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if kept := app.Pool.Stats().Idle; kept != domain.DatabaseIdleConns {
		t.Fatalf("%d of %d connections were kept", kept, domain.DatabaseIdleConns)
	}
}
