package sqlitedb

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
)

// connector opens connections through the registered driver and runs the
// configured pragmas on each one before database/sql sees it. This keeps
// sqlitedb independent of each driver's DSN parameter syntax.
type connector struct {
	base    driver.Connector
	pragmas []string
}

// Connect opens a connection and runs the pragmas on it.
func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: connect: %w", err)
	}
	for _, p := range c.pragmas {
		if err := execConn(ctx, conn, p); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("sqlitedb: %s: %w", p, err)
		}
	}
	return conn, nil
}

// Driver returns the underlying driver.
func (c *connector) Driver() driver.Driver { return c.base.Driver() }

// dsnConnector adapts a driver without driver.DriverContext.
type dsnConnector struct {
	drv driver.Driver
	dsn string
}

// Connect opens a connection with the driver's Open.
func (c dsnConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", c.dsn, err)
	}
	return conn, nil
}

// Driver returns the driver.
func (c dsnConnector) Driver() driver.Driver { return c.drv }

func baseConnector(drv driver.Driver, dsn string) (driver.Connector, error) {
	if dc, ok := drv.(driver.DriverContext); ok {
		c, err := dc.OpenConnector(dsn)
		if err != nil {
			return nil, fmt.Errorf("sqlitedb: open connector: %w", err)
		}
		return c, nil
	}
	return dsnConnector{drv: drv, dsn: dsn}, nil
}

// execConn runs a statement without arguments on a raw driver connection.
func execConn(ctx context.Context, conn driver.Conn, query string) error {
	if ex, ok := conn.(driver.ExecerContext); ok {
		_, err := ex.ExecContext(ctx, query, nil)
		if !errors.Is(err, driver.ErrSkip) {
			return err //nolint:wrapcheck // wrapped by the caller
		}
	}
	var (
		st  driver.Stmt
		err error
	)
	if pc, ok := conn.(driver.ConnPrepareContext); ok {
		st, err = pc.PrepareContext(ctx, query)
	} else {
		st, err = conn.Prepare(query)
	}
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	defer func() { _ = st.Close() }()
	if sc, ok := st.(driver.StmtExecContext); ok {
		_, err = sc.ExecContext(ctx, nil)
	} else {
		_, err = st.Exec(nil) //nolint:staticcheck // fallback for drivers without StmtExecContext
	}
	return err //nolint:wrapcheck // wrapped by the caller
}
