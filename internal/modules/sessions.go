package modules

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// Module sessions. The core never runs a module's SQL in a session signed in as the
// core's role: there a module's function, trigger or migration could leave the module's
// role with RESET ROLE and act as the core. It opens sessions signed in as the module's
// login instead, at the same database server and database as the core's DATABASE_URL,
// with the password the core keeps sealed for that module. From such a session RESET ROLE
// only returns to the module's login.

// ErrLoginOff is a module whose database login is turned off (the module is disabled or
// uninstalled with its data kept) or whose password the core no longer holds, so the
// core can't open a session as the module.
var ErrLoginOff = errors.New("modules: the module's database login is off")

// moduleSession is one module's pool of sessions, opened lazily with password.
type moduleSession struct {
	password string
	db       *sql.DB
}

// sessions caches the module pools, the database tag of role names and the core pool's
// connection settings that module sessions copy.
type sessions struct {
	mu    sync.Mutex
	tag   string
	base  *pgx.ConnConfig
	pools map[string]*moduleSession // by role
}

// PasswordSource returns a module's database password from the core's sealed copy, or
// "" when the core holds none.
type PasswordSource func(ctx context.Context, module string) (string, error)

// baseConfig is the core pool's connection settings: host, port, database, TLS and the
// rest, which a module session reuses with the module's login.
func (s *Schemas) baseConfig(ctx context.Context) (*pgx.ConnConfig, error) {
	s.ss.mu.Lock()
	if s.ss.base != nil {
		cfg := s.ss.base.Copy()
		s.ss.mu.Unlock()
		return cfg, nil
	}
	s.ss.mu.Unlock()
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var cfg *pgx.ConnConfig
	if err := conn.Raw(func(dc any) error {
		c, ok := dc.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("modules: the core pool's driver connection is %T, not pgx", dc)
		}
		cfg = c.Conn().Config()
		return nil
	}); err != nil {
		return nil, err
	}
	s.ss.mu.Lock()
	s.ss.base = cfg
	s.ss.mu.Unlock()
	return cfg.Copy(), nil
}

// moduleConfig is base signed in as role. The session takes the role's search_path (its
// schema), so the core pool's search_path setting is left out.
func moduleConfig(base *pgx.ConnConfig, role, password string) pgx.ConnConfig {
	cfg := base.Copy()
	cfg.User, cfg.Password = role, password
	cfg.RuntimeParams = map[string]string{}
	for k, v := range base.RuntimeParams {
		if k != "search_path" && k != "role" {
			cfg.RuntimeParams[k] = v
		}
	}
	return *cfg
}

// remember keeps password as role's current one. A pool opened with another password is
// closed, since Postgres refuses new sessions with it.
func (s *Schemas) remember(role, password string) {
	s.ss.mu.Lock()
	defer s.ss.mu.Unlock()
	if s.ss.pools == nil {
		s.ss.pools = map[string]*moduleSession{}
	}
	if old := s.ss.pools[role]; old != nil {
		if old.password == password {
			return
		}
		closeLater(old.db)
	}
	s.ss.pools[role] = &moduleSession{password: password}
}

// forget drops role's pool and password, so the next session reads the password again.
func (s *Schemas) forget(role string) {
	s.ss.mu.Lock()
	defer s.ss.mu.Unlock()
	if old := s.ss.pools[role]; old != nil {
		closeLater(old.db)
		delete(s.ss.pools, role)
	}
}

// closeLater closes a replaced pool without waiting for a read still using it.
func closeLater(db *sql.DB) {
	if db != nil {
		go func() { _ = db.Close() }()
	}
}

// pool returns role's pool for the module that owns schema, opening it with the
// remembered password or, when none is remembered, the one Password returns. cached
// reports a remembered password.
func (s *Schemas) pool(ctx context.Context, schema, role string) (db *sql.DB, cached bool, err error) {
	base, err := s.baseConfig(ctx)
	if err != nil {
		return nil, false, err
	}
	if db := s.cachedPool(base, role); db != nil {
		return db, true, nil
	}
	module := s.moduleForSchema(ctx, schema)
	if s.Password == nil {
		return nil, false, fmt.Errorf("%w: module %s has no password source", ErrLoginOff, module)
	}
	password, err := s.Password(ctx, module)
	if err != nil {
		return nil, false, err
	}
	if password == "" {
		return nil, false, fmt.Errorf("%w: module %s", ErrLoginOff, module)
	}
	s.ss.mu.Lock()
	defer s.ss.mu.Unlock()
	if s.ss.pools == nil {
		s.ss.pools = map[string]*moduleSession{}
	}
	if ms := s.ss.pools[role]; ms != nil {
		// Provision or another caller set a password while this one was read; theirs
		// is at least as new.
		if ms.db == nil {
			ms.db = stdlib.OpenDB(moduleConfig(base, role, ms.password))
		}
		return ms.db, true, nil
	}
	ms := &moduleSession{password: password, db: stdlib.OpenDB(moduleConfig(base, role, password))}
	s.ss.pools[role] = ms
	return ms.db, false, nil
}

// cachedPool is role's pool when its password is remembered, opened on first use.
func (s *Schemas) cachedPool(base *pgx.ConnConfig, role string) *sql.DB {
	s.ss.mu.Lock()
	defer s.ss.mu.Unlock()
	ms := s.ss.pools[role]
	if ms == nil {
		return nil
	}
	if ms.db == nil {
		ms.db = stdlib.OpenDB(moduleConfig(base, role, ms.password))
	}
	return ms.db
}

// loginRefused reports Postgres turning the login away: a wrong password (28P01) or a
// login that is off (28000).
func loginRefused(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "28P01" || pg.Code == "28000")
}

// moduleConn checks out one session signed in as role, the login of the module that owns
// schema. When Postgres refuses a remembered password (another core process provisioned a
// new one), the password is read again once from Password.
func (s *Schemas) moduleConn(ctx context.Context, schema, role string) (*sql.Conn, error) {
	db, cached, err := s.pool(ctx, schema, role)
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil && cached && loginRefused(err) && s.Password != nil {
		s.forget(role)
		if db, _, err = s.pool(ctx, schema, role); err != nil {
			return nil, err
		}
		conn, err = db.Conn(ctx)
	}
	if err != nil {
		if loginRefused(err) {
			return nil, fmt.Errorf("%w: %s: %v", ErrLoginOff, schema, err)
		}
		return nil, err
	}
	return conn, nil
}

// endTx rolls back whatever transaction conn has open and returns conn to its pool, or
// drops it when the rollback fails. ROLLBACK with no transaction open only warns.
func endTx(conn *sql.Conn) {
	if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		discard(conn)
		return
	}
	_ = conn.Close()
}

// discard drops conn from its pool instead of returning it, for a session whose state
// is unknown after an error.
func discard(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}
