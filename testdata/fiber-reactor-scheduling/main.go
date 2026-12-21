package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"runtime"

	"github.com/BananaLabs-OSS/Fiber/pulp"
)

type fixtureDriver struct{}
type fixtureConn struct{}
type fixtureTx struct{}

func (fixtureDriver) Open(string) (driver.Conn, error)  { return fixtureConn{}, nil }
func (fixtureConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (fixtureConn) Close() error                        { return nil }
func (fixtureConn) Begin() (driver.Tx, error)           { return fixtureTx{}, nil }
func (fixtureTx) Commit() error                         { return nil }
func (fixtureTx) Rollback() error                       { return nil }

var db *sql.DB

func transaction() error {
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func init() {
	sql.Register("fixture", fixtureDriver{})
	pulp.OnInit(func([]byte) error {
		var err error
		db, err = sql.Open("fixture", "")
		return err
	})
	pulp.OnShutdown(func() error { return db.Close() })
	pulp.Provide("transaction", func([]byte) ([]byte, error) {
		if err := transaction(); err != nil {
			return nil, err
		}
		return []byte("committed"), nil
	})
}

//go:wasmexport probe_goroutines
func probeGoroutines() uint32 { return uint32(runtime.NumGoroutine()) }

//go:wasmexport probe_queue_cleanup
func probeQueueCleanup() uint32 {
	if err := transaction(); err != nil {
		return 1
	}
	return 0
}

func main() {}
