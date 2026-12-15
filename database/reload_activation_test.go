package database

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"
)

// runReload calls f on its own goroutine and sends its error. A panic becomes
// an error, so a nil pool fails the test and does not stop the test process.
func runReload(f func() error) <-chan error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v", r)
			}
		}()
		done <- f()
	}()
	return done
}

func waitReload(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", what)
		return nil
	}
}

// GetActiveDatabase puts a database in activeDatabases before its activation,
// and the entry has no pool until the activation ends. A reload that arrived
// in between used the nil pool and the process panicked. The reload must wait
// for the activation, and then reload the database.
func TestReloadDuringActivation(t *testing.T) {
	const name = "test_reload_activation"

	ctx, conn, err := ContextWithDb(context.Background(), nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseConn(ctx, conn)
	dbe.DeleteDatabase(ctx, name)
	if _, err = dbe.CreateDatabase(ctx, name, "", true); err != nil {
		t.Fatal(err)
	}
	defer dbe.DeleteDatabase(ctx, name)

	// The listener calls the reload with a context that has no connection
	bg := context.Background()

	t.Run("pending activation", func(t *testing.T) {
		// The entry as GetActiveDatabase stores it. The test ends the
		// activation itself, so the activation stays open as long as needed.
		db := &Database{activation: make(chan struct{})}
		db.Name = name
		dbe.activeDatabases.Store(name, db)
		defer func() {
			// DeleteDatabase closes the pool of an entry: remove one
			// that the test left without a pool
			if db.pool == nil {
				dbe.activeDatabases.Delete(name)
			}
		}()

		all := runReload(func() error { return dbe.ReloadAllSchemas(bg) })
		one := runReload(func() error { return dbe.ReloadDatabaseSchema(bg, name) })
		cctx, cancel := context.WithCancel(bg)
		canceled := runReload(func() error { return dbe.ReloadDatabaseSchema(cctx, name) })

		select {
		case err := <-all:
			t.Fatalf("ReloadAllSchemas returned before the activation ended: %v", err)
		case err := <-one:
			t.Fatalf("ReloadDatabaseSchema returned before the activation ended: %v", err)
		case err := <-canceled:
			t.Fatalf("ReloadDatabaseSchema returned before its context was canceled: %v", err)
		case <-time.After(300 * time.Millisecond):
		}

		// A canceled context ends the wait: Stop cancels the context of
		// the listener and waits for its loop
		cancel()
		if err := waitReload(t, "the canceled ReloadDatabaseSchema", canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled ReloadDatabaseSchema: got %v, want context.Canceled", err)
		}

		if err := db.activate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := waitReload(t, "ReloadAllSchemas", all); err != nil {
			t.Fatalf("ReloadAllSchemas: %v", err)
		}
		if err := waitReload(t, "ReloadDatabaseSchema", one); err != nil {
			t.Fatalf("ReloadDatabaseSchema: %v", err)
		}
	})

	t.Run("failed activation", func(t *testing.T) {
		// The entry of a failed activation stays in activeDatabases until
		// GetActiveDatabase deletes it: the error is recorded, the channel
		// is closed and there is no pool.
		const failed = "test_reload_activation_failed"
		db := &Database{activation: make(chan struct{})}
		db.activationErr = errors.New("activation failed")
		close(db.activation)
		dbe.activeDatabases.Store(failed, db)
		defer dbe.activeDatabases.Delete(failed)

		err := waitReload(t, "ReloadAllSchemas", runReload(func() error { return dbe.ReloadAllSchemas(bg) }))
		if err != nil {
			t.Fatalf("ReloadAllSchemas: %v", err)
		}
		err = waitReload(t, "ReloadDatabaseSchema", runReload(func() error { return dbe.ReloadDatabaseSchema(bg, failed) }))
		if err == nil || !errors.Is(err, db.activationErr) {
			t.Fatalf("ReloadDatabaseSchema: got %v, want the activation error", err)
		}
	})
}

// The same on the real path, for the race detector: GetActiveDatabase
// activates a database while reloads run. The reloader starts when the entry
// is in activeDatabases, which is before the activation connects.
func TestReloadRacesActivation(t *testing.T) {
	const name = "test_reload_race"

	ctx, conn, err := ContextWithDb(context.Background(), nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseConn(ctx, conn)
	dbe.DeleteDatabase(ctx, name)
	if _, err = dbe.CreateDatabase(ctx, name, "", true); err != nil {
		t.Fatal(err)
	}
	defer dbe.DeleteDatabase(ctx, name)

	bg := context.Background()

	// waitEntry waits until GetActiveDatabase has stored the entry of dbName
	waitEntry := func(dbName string, stop <-chan struct{}) bool {
		for {
			if _, ok := dbe.activeDatabases.Load(dbName); ok {
				return true
			}
			select {
			case <-stop:
				return false
			default:
				runtime.Gosched()
			}
		}
	}

	t.Run("activation succeeds", func(t *testing.T) {
		for round := 0; round < 5; round++ {
			activated := make(chan struct{})
			reloads := runReload(func() error {
				if !waitEntry(name, activated) {
					return errors.New("the entry was never seen before the activation ended")
				}
				if err := dbe.ReloadDatabaseSchema(bg, name); err != nil {
					return err
				}
				return dbe.ReloadAllSchemas(bg)
			})
			db, err := dbe.GetActiveDatabase(ctx, name)
			close(activated)
			if err != nil {
				t.Fatal(err)
			}
			if err := waitReload(t, "the reloads", reloads); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			// deactivate the database for the next round
			dbe.activeDatabases.Delete(name)
			db.Close()
		}
	})

	t.Run("activation fails", func(t *testing.T) {
		const missing = "no_such_database_for_reload"
		// each round reloads every active database: keep the rounds few
		for round := 0; round < 10; round++ {
			activated := make(chan struct{})
			reloads := runReload(func() error {
				if !waitEntry(missing, activated) {
					// the activation failed before the reloader ran
					return nil
				}
				// an error is the expected answer: the database is not active
				dbe.ReloadDatabaseSchema(bg, missing)
				return dbe.ReloadAllSchemas(bg)
			})
			_, err := dbe.GetActiveDatabase(ctx, missing)
			close(activated)
			if err == nil {
				t.Fatal("GetActiveDatabase of a missing database returned no error")
			}
			if err := waitReload(t, "the reloads", reloads); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	})
}
