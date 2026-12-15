package database

import (
	"testing"
	"time"
)

// The pool of a database takes its idle time and its lifetime from the
// configuration (the suite runs with the defaults of both). pgxpool closes
// idle connections only on its health check, so the period of the check
// must not be longer than the idle time.
func TestPoolTakesIdleTimeAndLifetimeFromConfig(t *testing.T) {
	idle := time.Duration(dbe.config.PoolMaxIdleTime) * time.Second
	lifetime := time.Duration(dbe.config.PoolMaxLifetime) * time.Second
	if idle != 30*time.Second || lifetime != 30*time.Minute {
		t.Fatalf("the suite must run with the defaults, got idle time %v and lifetime %v", idle, lifetime)
	}
	pc := dbe.mainDb.pool.Config()
	if pc.MaxConnIdleTime != idle {
		t.Errorf("MaxConnIdleTime: got %v, want %v", pc.MaxConnIdleTime, idle)
	}
	if pc.HealthCheckPeriod > idle {
		t.Errorf("HealthCheckPeriod: got %v, want at most the idle time %v", pc.HealthCheckPeriod, idle)
	}
	if pc.MaxConnLifetime != lifetime {
		t.Errorf("MaxConnLifetime: got %v, want %v", pc.MaxConnLifetime, lifetime)
	}
}
