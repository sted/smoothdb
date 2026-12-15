package test_api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sted/smoothdb/test"
)

// The suite's server names clock.read_marker in Database.ReadMarkerFunction
// (see TestMain).

// the marker of misc/read_marker.sql: <generation uuid>.<bound>
var clockMarker = regexp.MustCompile(`^([0-9a-f-]{36})\.([0-9]+)$`)

// clockSQL is misc/read_marker.sql, the script that a deployment installs.
func clockSQL(t *testing.T) string {
	t.Helper()
	sql, err := os.ReadFile("../../misc/read_marker.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(sql)
}

// readMarkerConn is a connection to a test database, as its owner.
func readMarkerConn(t *testing.T, dbname string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), "postgresql://postgres:postgres@localhost:5432/"+dbname)
	if err != nil {
		t.Fatalf("cannot connect to %s: %v", dbname, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func mustExec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// splitMarker answers the generation and the bound of a clock marker.
func splitMarker(t *testing.T, headers http.Header) (generation string, bound int64) {
	t.Helper()
	m := clockMarker.FindStringSubmatch(headers.Get("Read-Marker"))
	if m == nil {
		t.Fatalf("Read-Marker %q is not <generation>.<bound>", headers.Get("Read-Marker"))
	}
	bound, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return m[1], bound
}

func noMarker(t *testing.T, _ []byte, headers http.Header) {
	if v, ok := headers["Read-Marker"]; ok {
		t.Errorf("unexpected Read-Marker %q", v)
	}
	if strings.Contains(headers.Get("Preference-Applied"), "read-marker") {
		t.Errorf("unexpected Preference-Applied %q", headers.Get("Preference-Applied"))
	}
}

// createReadMarkerFixtures installs the clock in dbtest and builds the rm
// schema: a stamped table under row level security, and a view of it. user1
// may ask for a marker, user2 may not.
func createReadMarkerFixtures(t *testing.T) {
	t.Helper()
	execSQLAndReload(t, `
		DROP SCHEMA IF EXISTS clock CASCADE;
		CREATE SCHEMA clock;
		SET search_path = clock;
		`+clockSQL(t)+`
		RESET search_path;
		DROP SCHEMA IF EXISTS rm CASCADE;
		CREATE SCHEMA rm;
		CREATE TABLE rm.orders (
			id int PRIMARY KEY,
			note text,
			owner name,
			stamp bigint NOT NULL
		);
		-- OLD is null in an insert
		CREATE FUNCTION rm.orders_stamp() RETURNS trigger LANGUAGE plpgsql AS
			$$ BEGIN NEW.stamp := clock.read_stamp(OLD.stamp); RETURN NEW; END $$;
		CREATE TRIGGER stamp BEFORE INSERT OR UPDATE ON rm.orders
			FOR EACH ROW EXECUTE FUNCTION rm.orders_stamp();
		CREATE VIEW rm.orders_view AS SELECT id, note FROM rm.orders;
		CREATE FUNCTION rm.one() RETURNS int LANGUAGE sql STABLE AS 'SELECT 1';
		INSERT INTO rm.orders (id, note, owner)
			SELECT g, 'n' || g, CASE WHEN g <= 3 THEN 'user1' ELSE 'user2' END
			FROM generate_series(1, 5) g;
		ALTER TABLE rm.orders ENABLE ROW LEVEL SECURITY;
		CREATE POLICY own ON rm.orders USING (owner = current_user);
		GRANT USAGE ON SCHEMA rm TO user1, user2;
		GRANT SELECT, INSERT, UPDATE ON rm.orders TO user1, user2;
		GRANT USAGE ON SCHEMA clock TO user1, user2;
		GRANT EXECUTE ON FUNCTION clock.read_marker() TO user1;
	`)
}

func TestReadMarker(t *testing.T) {
	createReadMarkerFixtures(t)

	config := test.Config{
		BaseUrl: "http://localhost:8082/api/dbtest",
		CommonHeaders: test.Headers{
			"Authorization":   {adminToken},
			"Accept-Profile":  {"rm"},
			"Content-Profile": {"rm"},
		},
	}
	marker := test.Headers{"Prefer": {"read-marker"}}
	hasMarker := func(t *testing.T, _ []byte, headers http.Header) {
		splitMarker(t, headers)
		if got := headers.Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("Cache-Control %q", got)
		}
	}
	rows := `[{"id":1,"note":"n1"},{"id":2,"note":"n2"},{"id":3,"note":"n3"},{"id":4,"note":"n4"},{"id":5,"note":"n5"}]`

	tests := []test.Test{
		{
			Description:     "a read without the preference has no marker",
			Query:           "/orders?select=id,note&order=id",
			Expected:        rows,
			ExpectedHeaders: map[string]string{"Cache-Control": ""},
			Check:           noMarker,
			Status:          200,
		},
		{
			// the statements are new to the connection: the variables go first
			Description:     "a read with the preference has a marker and the same rows",
			Query:           "/orders?select=id,note&order=id",
			Headers:         marker,
			Expected:        rows,
			ExpectedHeaders: map[string]string{"Preference-Applied": "read-marker"},
			Check:           hasMarker,
			Status:          200,
		},
		{
			// the connection has the statements: one batch behind the variables
			Description:     "the same read again",
			Query:           "/orders?select=id,note&order=id",
			Headers:         marker,
			Expected:        rows,
			ExpectedHeaders: map[string]string{"Preference-Applied": "read-marker"},
			Check:           hasMarker,
			Status:          200,
		},
		{
			Description: "an empty page has a marker",
			Query:       "/orders?id=eq.999",
			Headers:     marker,
			Expected:    `[]`,
			Check:       hasMarker,
			Status:      200,
		},
		{
			Description: "a page of a counted read has a marker and its count",
			Query:       "/orders?select=id&order=id&limit=2",
			Headers:     test.Headers{"Prefer": {"read-marker, count=exact"}},
			Expected:    `[{"id":1},{"id":2}]`,
			ExpectedHeaders: map[string]string{
				"Preference-Applied": "count=exact, read-marker",
				"Content-Range":      "0-1/5",
			},
			Check:  hasMarker,
			Status: 206,
		},
		{
			Description: "an offset past the total has no marker",
			Query:       "/orders?select=id&order=id&offset=50",
			Headers:     test.Headers{"Prefer": {"read-marker, count=exact"}},
			Check:       noMarker,
			Status:      416,
		},
		{
			Description: "a single object asked of several rows has no marker",
			Query:       "/orders?select=id",
			Headers:     test.Headers{"Prefer": {"read-marker"}, "Accept": {"application/vnd.pgrst.object+json"}},
			Check:       noMarker,
			Status:      406,
		},
		{
			Description: "a view has a marker",
			Query:       "/orders_view?id=eq.1",
			Headers:     marker,
			Expected:    `[{"id":1,"note":"n1"}]`,
			Check:       hasMarker,
			Status:      200,
		},
		{
			Description: "a HEAD has a marker",
			Method:      "HEAD",
			Query:       "/orders?id=eq.1",
			Headers:     marker,
			Check:       hasMarker,
			Status:      200,
		},
		{
			Description:     "a browser may read the marker of another origin",
			Query:           "/orders?id=eq.1",
			Headers:         test.Headers{"Prefer": {"read-marker"}, "Origin": {"http://example.com"}},
			ExpectedHeaders: map[string]string{"Access-Control-Expose-Headers": "Read-Marker"},
			Check:           hasMarker,
			Status:          200,
		},
		{
			Description: "a function call has no marker",
			Query:       "/rpc/one",
			Headers:     marker,
			Expected:    `1`,
			Check:       noMarker,
			Status:      200,
		},
		{
			Description: "a write has no marker",
			Method:      "POST",
			Query:       "/orders",
			Body:        `{"id": 6, "note": "n6", "owner": "user2"}`,
			Headers:     test.Headers{"Prefer": {"read-marker, return=representation"}},
			Check:       noMarker,
			Status:      201,
		},
		{
			// the policy hides the rows of user2, with or without a marker
			Description: "a role with the grant reads its rows with a marker",
			Query:       "/orders?select=id&order=id",
			Headers:     test.Headers{"Authorization": {user1Token}, "Prefer": {"read-marker"}},
			Expected:    `[{"id":1},{"id":2},{"id":3}]`,
			Check:       hasMarker,
			Status:      200,
		},
		{
			Description: "a role without the grant is refused the marker",
			Query:       "/orders?select=id&order=id",
			Headers:     test.Headers{"Authorization": {user2Token}, "Prefer": {"read-marker"}},
			Check:       noMarker,
			Status:      403,
		},
		{
			Description: "and reads without it",
			Query:       "/orders?select=id&order=id",
			Headers:     test.Headers{"Authorization": {user2Token}},
			Expected:    `[{"id":4},{"id":5},{"id":6}]`,
			Check:       noMarker,
			Status:      200,
		},
	}
	test.Execute(t, config, tests)
}

// A bound is a 64 bit integer: the filter and the rows keep every digit of a
// stamp above 2^53.
func TestReadMarkerLargeStamps(t *testing.T) {
	createReadMarkerFixtures(t)
	conn := readMarkerConn(t, "dbtest")
	// stamps by hand: the trigger is off
	mustExec(t, conn, `ALTER TABLE rm.orders DISABLE TRIGGER stamp;
		INSERT INTO rm.orders (id, stamp) VALUES (100, 9007199254740992), (101, 9007199254740993)`)

	config := test.Config{
		BaseUrl:       "http://localhost:8082/api/dbtest",
		CommonHeaders: test.Headers{"Authorization": {adminToken}, "Accept-Profile": {"rm"}},
	}
	test.Execute(t, config, []test.Test{
		{
			Description: "gte above 2^53",
			Query:       "/orders?select=id,stamp&stamp=gte.9007199254740993",
			Headers:     test.Headers{"Prefer": {"read-marker"}},
			Check: func(t *testing.T, body []byte, _ http.Header) {
				if string(body) != `[{"id":101,"stamp":9007199254740993}]` {
					t.Errorf("got %s", body)
				}
			},
			Status: 200,
		},
	})
}

// fetchVisit reads the orders at or above bound, all of them for a negative
// bound, and answers their notes by id with the marker of the read.
func fetchVisit(base string, bound int64) (notes map[int]string, marker string, err error) {
	query := "/orders?select=id,note&order=id"
	if bound >= 0 {
		query += "&stamp=gte." + strconv.FormatInt(bound, 10)
	}
	body, headers, status, err := test.Exec(test.InitClient(), test.Config{BaseUrl: base}, &test.Command{
		Query: query,
		Headers: test.Headers{
			"Authorization":  {adminToken},
			"Accept-Profile": {"rm"},
			"Prefer":         {"read-marker"},
		},
	})
	if err != nil {
		return nil, "", err
	}
	if status != 200 {
		return nil, "", fmt.Errorf("status %d: %s", status, body)
	}
	var rows []struct {
		Id   int
		Note string
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, "", err
	}
	notes = map[int]string{}
	for _, row := range rows {
		notes[row.Id] = row.Note
	}
	return notes, headers.Get("Read-Marker"), nil
}

// visit is fetchVisit for the goroutine of the test.
func visit(t *testing.T, base string, bound int64) (notes map[int]string, generation string, next int64) {
	t.Helper()
	notes, marker, err := fetchVisit(base, bound)
	if err != nil {
		t.Fatalf("visit: %v", err)
	}
	generation, next = splitMarker(t, http.Header{"Read-Marker": {marker}})
	return notes, generation, next
}

// A write that a read does not see is at or above the bound of that read: the
// next visit finds it, with the bound of the previous one. A new row counts
// as a write.
func TestReadMarkerFindsLaterWrites(t *testing.T) {
	createReadMarkerFixtures(t)
	base := "http://localhost:8082/api/dbtest"
	ctx := context.Background()
	writer := readMarkerConn(t, "dbtest")

	// a write still open while the read runs, committed after it
	mustExec(t, writer, `BEGIN`)
	mustExec(t, writer, `UPDATE rm.orders SET note = 'open' WHERE id = 1`)
	notes, generation, bound := visit(t, base, -1)
	if notes[1] != "n1" || len(notes) != 5 {
		t.Fatalf("the first visit read %v", notes)
	}
	mustExec(t, writer, `COMMIT`)
	mustExec(t, writer, `INSERT INTO rm.orders (id, note) VALUES (7, 'new')`)
	// a writer cannot choose its stamp: a copy that carries old stamps is
	// a write of now
	mustExec(t, writer, `INSERT INTO rm.orders (id, note, stamp) VALUES (8, 'copied', 1)`)
	mustExec(t, writer, `UPDATE rm.orders SET stamp = 1 WHERE id = 2`)

	notes, generation2, bound2 := visit(t, base, bound)
	if notes[1] != "open" || notes[7] != "new" {
		t.Errorf("the second visit missed a write: %v", notes)
	}
	if notes[8] != "copied" || notes[2] != "n2" {
		t.Errorf("the second visit missed a write that sent its own stamp: %v", notes)
	}
	if generation2 != generation || bound2 < bound {
		t.Errorf("marker %s.%d after %s.%d", generation2, bound2, generation, bound)
	}

	// a row written twice keeps a stamp above its previous one, also when the
	// second writer has the lower transaction id
	first, second := readMarkerConn(t, "dbtest"), readMarkerConn(t, "dbtest")
	mustExec(t, second, `BEGIN`)
	var low int64
	if err := second.QueryRow(ctx, `SELECT clock.read_stamp()`).Scan(&low); err != nil {
		t.Fatal(err)
	}
	var before, after int64
	if err := first.QueryRow(ctx, `UPDATE rm.orders SET note = 'first' WHERE id = 2 RETURNING stamp`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := second.QueryRow(ctx, `UPDATE rm.orders SET note = 'second' WHERE id = 2 RETURNING stamp`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	mustExec(t, second, `COMMIT`)
	if low >= before || after <= before {
		t.Errorf("stamps: the second writer has %d, the row went from %d to %d", low, before, after)
	}
}

// A visit of several pages keeps the bound of the previous visit, and saves
// the marker of its first page: a write behind the position of a later page
// is at or above that marker.
func TestReadMarkerPages(t *testing.T) {
	createReadMarkerFixtures(t)
	conn := readMarkerConn(t, "dbtest")
	client := test.InitClient()
	page := func(query string) (ids []int, bound int64) {
		t.Helper()
		body, headers, status, err := test.Exec(client, test.Config{BaseUrl: "http://localhost:8082/api/dbtest"}, &test.Command{
			Query: "/orders?select=id&order=id&limit=2" + query,
			Headers: test.Headers{
				"Authorization":  {adminToken},
				"Accept-Profile": {"rm"},
				"Prefer":         {"read-marker"},
			},
		})
		if err != nil || status != 200 {
			t.Fatalf("page %q: status %d, %v: %s", query, status, err, body)
		}
		var rows []struct{ Id int }
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			ids = append(ids, row.Id)
		}
		_, bound = splitMarker(t, *headers)
		return ids, bound
	}

	ids, first := page("")
	if len(ids) != 2 || ids[1] != 2 {
		t.Fatalf("the first page read %v", ids)
	}
	// a write behind the position of the next page
	mustExec(t, conn, `UPDATE rm.orders SET note = 'behind' WHERE id = 1`)
	for len(ids) != 0 {
		// every page has a marker, also the empty one that ends the visit
		ids, _ = page("&id=gt." + strconv.Itoa(ids[len(ids)-1]))
	}
	notes, _, _ := visit(t, "http://localhost:8082/api/dbtest", first)
	if notes[1] != "behind" {
		t.Errorf("the next visit missed the write behind the pages: %v", notes)
	}
}

// The clock starts a new history after a restore: another generation, and
// stamps above every stamp of the restored data.
func TestReadMarkerReset(t *testing.T) {
	createReadMarkerFixtures(t)
	base := "http://localhost:8082/api/dbtest"
	ctx := context.Background()
	conn := readMarkerConn(t, "dbtest")

	_, generation, bound := visit(t, base, -1)
	// a restored stamp far above the transaction ids of this cluster
	above := bound + 1_000_000_000
	mustExec(t, conn, `SELECT clock.read_clock_reset($1)`, above)

	_, generation2, bound2 := visit(t, base, -1)
	if generation2 == generation {
		t.Errorf("the generation is still %s", generation)
	}
	if bound2 <= above {
		t.Errorf("the bound %d is not above %d", bound2, above)
	}
	var stamp int64
	if err := conn.QueryRow(ctx, `UPDATE rm.orders SET note = 'later' WHERE id = 1 RETURNING stamp`).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	if stamp < bound2 {
		t.Errorf("the stamp %d is below the bound %d", stamp, bound2)
	}

	// a reset that cannot give a usable clock fails, and changes nothing
	for name, sql := range map[string]string{
		"null":     `SELECT clock.read_clock_reset(NULL)`,
		"negative": `SELECT clock.read_clock_reset(-1)`,
		// the base plus a transaction id would not fit the stamp
		"too high": `SELECT clock.read_clock_reset(9223372036854775807)`,
	} {
		if _, err := conn.Exec(ctx, sql); err == nil {
			t.Errorf("the reset to a %s value did not fail", name)
		}
	}
	if _, generation3, bound3 := visit(t, base, -1); generation3 != generation2 || bound3 < bound2 {
		t.Errorf("marker %s.%d after the refused resets of %s.%d", generation3, bound3, generation2, bound2)
	}

	// a reset gives a clock that lost its row a new one
	var n int
	mustExec(t, conn, `BEGIN`)
	mustExec(t, conn, `DELETE FROM clock.read_clock`)
	mustExec(t, conn, `SELECT clock.read_clock_reset(77)`)
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM clock.read_clock WHERE base = 77`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `ROLLBACK`)
	if n != 1 {
		t.Errorf("the reset left %d rows in a clock with no row", n)
	}
}

// waitBlocked waits for a session to wait on the advisory lock key.
func waitBlocked(t *testing.T, conn *pgx.Conn, key int) {
	t.Helper()
	for range 500 {
		var n int
		err := conn.QueryRow(context.Background(),
			`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = $1 AND NOT granted`, key).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no session waits on the gate")
}

// The marker is taken before the rows. The provider of this test waits on a
// gate, before or after it takes the bound, and a write commits meanwhile:
// the page that follows shows the write, or its bound covers it.
func TestReadMarkerComesBeforeTheRows(t *testing.T) {
	const dbname = "dbtest_marker"
	const gate = 4242
	adminConfig := test.Config{
		BaseUrl:       "http://localhost:8082/admin",
		CommonHeaders: test.Headers{"Authorization": {adminToken}},
	}
	test.Prepare(adminConfig, []test.Command{
		{Method: "DELETE", Query: "/databases/" + dbname},
		{Method: "POST", Query: "/databases", Body: `{"name": "` + dbname + `"}`},
	})
	t.Cleanup(func() {
		test.Prepare(adminConfig, []test.Command{{Method: "DELETE", Query: "/databases/" + dbname}})
	})
	base := "http://localhost:8082/api/" + dbname
	ctx := context.Background()
	owner := readMarkerConn(t, dbname)
	mustExec(t, owner, `
		CREATE SCHEMA clock_real;
		SET search_path = clock_real;
		`+clockSQL(t)+`
		RESET search_path;
		CREATE SCHEMA clock;
		CREATE TABLE clock.gate (wait text);
		INSERT INTO clock.gate VALUES ('');
		CREATE FUNCTION clock.read_marker() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE
			marker text;
		BEGIN
			IF (SELECT wait FROM clock.gate) = 'before' THEN
				PERFORM pg_advisory_xact_lock_shared(4242);
			END IF;
			marker := clock_real.read_marker();
			IF (SELECT wait FROM clock.gate) = 'after' THEN
				PERFORM pg_advisory_xact_lock_shared(4242);
			END IF;
			RETURN marker;
		END $$;
		CREATE SCHEMA rm;
		CREATE TABLE rm.orders (id int PRIMARY KEY, note text, stamp bigint NOT NULL);
		CREATE FUNCTION rm.orders_stamp() RETURNS trigger LANGUAGE plpgsql AS
			$f$ BEGIN NEW.stamp := clock_real.read_stamp(OLD.stamp); RETURN NEW; END $f$;
		CREATE TRIGGER stamp BEFORE INSERT OR UPDATE ON rm.orders
			FOR EACH ROW EXECUTE FUNCTION rm.orders_stamp();
		INSERT INTO rm.orders (id, note) VALUES (1, 'n1'), (2, 'n2');
	`)
	holder, writer := readMarkerConn(t, dbname), readMarkerConn(t, dbname)

	for id, wait := range map[int]string{1: "before", 2: "after"} {
		t.Run("a commit while the provider waits "+wait+" the bound", func(t *testing.T) {
			mustExec(t, owner, `UPDATE clock.gate SET wait = $1`, wait)
			mustExec(t, holder, `SELECT pg_advisory_lock($1)`, gate)
			mustExec(t, writer, `BEGIN`)
			var stamp int64
			if err := writer.QueryRow(ctx, `UPDATE rm.orders SET note = 'changed' WHERE id = $1 RETURNING stamp`, id).Scan(&stamp); err != nil {
				t.Fatal(err)
			}
			type page struct {
				notes  map[int]string
				marker string
				err    error
			}
			done := make(chan page)
			go func() {
				notes, marker, err := fetchVisit(base, -1)
				done <- page{notes, marker, err}
			}()
			waitBlocked(t, owner, gate)
			mustExec(t, writer, `COMMIT`)
			mustExec(t, holder, `SELECT pg_advisory_unlock($1)`, gate)
			first := <-done
			if first.err != nil {
				t.Fatal(first.err)
			}
			_, bound := splitMarker(t, http.Header{"Read-Marker": {first.marker}})

			// the rows come after the provider, so they show the commit
			if first.notes[id] != "changed" {
				t.Errorf("the page read %q for the row, with the bound %d and the stamp %d",
					first.notes[id], bound, stamp)
			}
			if wait == "after" {
				// the bound is taken while the write is open: the next visit
				// reads the row again
				again, _, _ := visit(t, base, bound)
				if bound > stamp || again[id] != "changed" {
					t.Errorf("the bound %d is above the stamp %d, or the next visit missed the row: %v", bound, stamp, again)
				}
			}
		})
	}
}

// A provider answers any value that fits a header; SmoothDB refuses the rest
// and a database with no provider.
func TestReadMarkerProviders(t *testing.T) {
	const dbname = "dbtest_provider"
	adminConfig := test.Config{
		BaseUrl:       "http://localhost:8082/admin",
		CommonHeaders: test.Headers{"Authorization": {adminToken}},
	}
	test.Prepare(adminConfig, []test.Command{
		{Method: "DELETE", Query: "/databases/" + dbname},
		{Method: "POST", Query: "/databases", Body: `{"name": "` + dbname + `"}`},
	})
	t.Cleanup(func() {
		test.Prepare(adminConfig, []test.Command{{Method: "DELETE", Query: "/databases/" + dbname}})
	})
	owner := readMarkerConn(t, dbname)
	mustExec(t, owner, `CREATE TABLE public.items (id int PRIMARY KEY); INSERT INTO public.items VALUES (1)`)
	config := test.Config{
		BaseUrl:       "http://localhost:8082/api/" + dbname,
		CommonHeaders: test.Headers{"Authorization": {adminToken}},
	}
	marker := test.Headers{"Prefer": {"read-marker"}}
	provider := func(body string) {
		mustExec(t, owner, `CREATE SCHEMA IF NOT EXISTS clock;
			DROP FUNCTION IF EXISTS clock.read_marker();
			CREATE FUNCTION clock.read_marker() `+body)
	}

	// no provider: a plain read makes no call, a read with the preference fails
	test.Execute(t, config, []test.Test{
		{Description: "plain read, no provider", Query: "/items", Expected: `[{"id":1}]`, Check: noMarker, Status: 200},
		// PostgreSQL's 3F000: the schema of the provider does not exist
		{Description: "marker read, no provider", Query: "/items", Headers: marker, Check: noMarker, Status: 400},
	})

	provider(`RETURNS bigint LANGUAGE sql AS 'SELECT 42'`)
	test.Execute(t, config, []test.Test{
		{Description: "a provider of another type", Query: "/items", Headers: marker, Expected: `[{"id":1}]`,
			ExpectedHeaders: map[string]string{"Read-Marker": "42"}, Status: 200},
	})

	for name, body := range map[string]string{
		"null":             `RETURNS text LANGUAGE sql AS 'SELECT NULL'`,
		"empty":            `RETURNS text LANGUAGE sql AS $$ SELECT '' $$`,
		"a forbidden byte": `RETURNS text LANGUAGE sql AS $$ SELECT E'a\r\nSet-Cookie: x=1' $$`,
		"too long":         `RETURNS text LANGUAGE sql AS $$ SELECT repeat('a', 161) $$`,
		"no value":         `RETURNS SETOF text LANGUAGE sql AS $$ SELECT 'a' WHERE false $$`,
		"two values":       `RETURNS SETOF text LANGUAGE sql AS $$ VALUES ('a'), ('b') $$`,
	} {
		provider(body)
		test.Execute(t, config, []test.Test{
			{Description: "a provider that answers " + name, Query: "/items", Headers: marker, Check: noMarker, Status: 500},
			{Description: "a plain read beside it", Query: "/items", Expected: `[{"id":1}]`, Check: noMarker, Status: 200},
		})
	}

	// the error of the provider is the error of the read
	provider(`RETURNS text LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no clock'; END $$`)
	test.Execute(t, config, []test.Test{
		{Description: "a provider that fails", Query: "/items", Headers: marker, Check: noMarker, Status: 400},
	})
}
