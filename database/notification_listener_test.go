package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stop must interrupt the listener even while it is blocked in
// WaitForNotification, and return only once the loop has exited and its
// dedicated connection is closed. It used to leave both behind: the stop
// channel was only checked between notifications.
func TestListenerStopInterruptsWait(t *testing.T) {
	l := NewNotificationListener(dbe.config.URL, nil, nil)
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Let the listener connect and block waiting for notifications
	time.Sleep(200 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		l.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not return: listener stuck in WaitForNotification")
	}

	// The listener must be restartable after a stop
	if err := l.Start(context.Background()); err != nil {
		t.Fatalf("restart after Stop failed: %v", err)
	}
	l.Stop()
}

// A notification sent while the listener has no connection is lost. After a
// reconnect the listener must run the schema reload itself, once. The first
// connection runs no reload: the engine has just read the schema.
func TestListenerReloadsAfterReconnect(t *testing.T) {
	// A channel of its own: other test processes listen on the default one
	const channel = "smoothdb_reconnect_test"
	ctx := context.Background()

	config := &ListenerConfig{Channel: channel, Enabled: true, ReconnectDelay: 50 * time.Millisecond}
	l := NewNotificationListener(dbe.config.URL, config, nil)
	payloads := make(chan string, 16)
	l.RegisterHandler("reload schema", func(ctx context.Context, payload string) error {
		payloads <- payload
		return nil
	})
	if err := l.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer l.Stop()

	admin, err := pgx.Connect(ctx, dbe.config.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	// listenerPid waits for the backend of the listener: one that is idle
	// after its LISTEN, and is not the backend that the test terminated.
	listenerPid := func(not uint32) uint32 {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var pid uint32
			err := admin.QueryRow(ctx,
				`SELECT pid FROM pg_stat_activity WHERE query = $1 AND state = 'idle' AND pid <> $2`,
				"LISTEN "+channel, not).Scan(&pid)
			if err == nil {
				return pid
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatal("no backend listens on the channel")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	nextPayload := func(what string) string {
		t.Helper()
		select {
		case payload := <-payloads:
			return payload
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the reload handler did not run", what)
			return ""
		}
	}
	notify := func(payload string) {
		t.Helper()
		if _, err := admin.Exec(ctx, "SELECT pg_notify($1, $2)", channel, payload); err != nil {
			t.Fatal(err)
		}
	}

	first := listenerPid(0)
	// The first call of the handler is for this notification, so the first
	// connection ran no reload of its own
	notify("reload schema one")
	if got := nextPayload("first connection"); got != "reload schema one" {
		t.Fatalf("first connection: the handler got %q, want the notification", got)
	}

	if _, err := admin.Exec(ctx, "SELECT pg_terminate_backend($1)", first); err != nil {
		t.Fatal(err)
	}
	// The listener has a new backend: it did reconnect
	listenerPid(first)

	if got := nextPayload("after the reconnect"); got != "reload schema" {
		t.Fatalf("after the reconnect: the handler got %q, want a reload of all schemas", got)
	}
	// One reload for the reconnect, then the notifications as before
	notify("reload schema two")
	if got := nextPayload("second connection"); got != "reload schema two" {
		t.Fatalf("second connection: the handler got %q, want the notification", got)
	}
}
