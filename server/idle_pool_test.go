package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sted/smoothdb/database"
)

// The pool defaults follow PostgREST 16.4: db-pool = 10, no minimum, and
// db-pool-max-idletime = 30 seconds (Config.hs).
func TestPoolDefaults(t *testing.T) {
	var defaults map[string]any
	raw, _ := json.Marshal(database.DefaultConfig())
	json.Unmarshal(raw, &defaults)
	for key, want := range map[string]float64{
		"MinPoolConnections": 0,
		"MaxPoolConnections": 10,
		"PoolMaxIdleTime":    30,
		"PoolMaxLifetime":    1800,
	} {
		if got := defaults[key]; got != want {
			t.Errorf("default %s: got %v, want %v", key, got, want)
		}
	}
}

// SmoothDB opens one pool for each database that a request reaches. A pool
// that kept a minimum of connections held them until the server stopped, so
// a client that moved across many databases used up max_connections of
// PostgreSQL. With no minimum and an idle time, a database that nothing uses
// holds no connection.
func TestIdleDatabaseHoldsNoConnection(t *testing.T) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, superuserURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	const dbName = "idlepool_db"
	drop := `DROP DATABASE IF EXISTS ` + dbName + ` WITH (FORCE)`
	adminTxExec(t, admin, drop, `CREATE DATABASE `+dbName)
	defer adminTxExec(t, admin, drop)

	// The connections of the server on the second database. The connection
	// of the test is on the postgres database, so it is not counted.
	count := func(t *testing.T) int {
		t.Helper()
		var n int
		err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = $1`, dbName).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// start runs a server, sends one request to the second database and
	// returns the function that stops the server.
	start := func(t *testing.T, addr string, config map[string]any) (stop func()) {
		t.Helper()
		base := map[string]any{
			"Address":           addr,
			"AllowAnon":         true,
			"Database.AnonRole": "postgres",
			"EnableAdminRoute":  false,
		}
		for k, v := range config {
			base[k] = v
		}
		s := newTestServer(t, base)
		done := startTestServer(t, s)
		stop = func() {
			s.Shutdown(context.Background())
			<-done
		}
		if got := statusWithin(t, "http://"+addr+"/api/"+dbName+"/"); got != http.StatusOK {
			stop()
			t.Fatalf("GET on %s: got status %d, want 200", dbName, got)
		}
		return stop
	}

	t.Run("no minimum and an idle time", func(t *testing.T) {
		// MinPoolConnections is not set: the default applies.
		stop := start(t, "localhost:8143", map[string]any{"Database.PoolMaxIdleTime": 1})
		defer stop()
		// The probe sees the connection that served the request.
		if n := count(t); n < 1 {
			t.Fatalf("right after the request: %d connections on %s, want at least 1", n, dbName)
		}
		deadline := time.Now().Add(5 * time.Second)
		n := count(t)
		for n > 0 && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			n = count(t)
		}
		if n != 0 {
			t.Errorf("after the idle time: %d connections on %s, want 0", n, dbName)
		}
	})

	// Positive control: the settings before the change. pgxpool never closes
	// the minimum of a pool, so the connections stay.
	t.Run("the old defaults keep the minimum", func(t *testing.T) {
		stop := start(t, "localhost:8143", map[string]any{
			"Database.MinPoolConnections": int32(10),
			"Database.MaxPoolConnections": int32(100),
			"Database.PoolMaxIdleTime":    0,
		})
		defer stop()
		// longer than the wait of the first case: idle time plus health check
		time.Sleep(3 * time.Second)
		if n := count(t); n < 10 {
			t.Errorf("with a minimum of 10: %d connections on %s, want at least 10", n, dbName)
		}
	})
}
