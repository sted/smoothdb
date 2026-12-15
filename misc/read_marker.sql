-- The read marker clock: the provider of Prefer: read-marker and the stamps
-- of the rows that a client reads incrementally.
--
-- A client sends Prefer: read-marker with a GET of a table or a view. SmoothDB
-- calls read_marker() before it reads the rows, and answers its value in the
-- Read-Marker header: <generation>.<bound>. On its next visit the client
-- filters with the bound of the previous visit: ?stamp=gte.<bound>. The filter
-- returns every row that changed since that visit. It can return a row twice.
--
-- The clock is the transaction id of PostgreSQL plus a base. A transaction
-- that a snapshot does not see has an id at or above the xmin of that
-- snapshot, so its stamp is at or above the bound.
--
-- Install the script once in each database. It creates its objects in the
-- first schema of the search path. Name the function with that schema in
-- Database.ReadMarkerFunction, here clock.read_marker:
--
--   psql -d mydb -c 'CREATE SCHEMA clock'
--   PGOPTIONS='-c search_path=clock' psql -d mydb -f read_marker.sql
--
-- The functions find the clock whatever the search path of their caller:
-- PostgreSQL resolves the names of a RETURN or BEGIN ATOMIC body when it
-- creates the function.
--
-- Grants. A role needs USAGE on the schema, and EXECUTE on read_marker() to
-- ask for a marker: the bound shows the activity of the whole cluster, so no
-- role has it by default. Every role can stamp. Only the owner resets.
--
--   GRANT USAGE ON SCHEMA clock TO web_user;
--   GRANT EXECUTE ON FUNCTION clock.read_marker() TO web_user;
--
-- Stamps. Each covered write stamps its row in its own transaction. Declare
-- the stamp column NOT NULL and set it in a trigger of each insert and each
-- update. The trigger replaces the value that the writer sends: a default
-- stamps only the writer that sends none, and a copy or an import that
-- carries an old stamp stays below the next bound.
--
--   CREATE TABLE orders (id int PRIMARY KEY, stamp bigint NOT NULL);
--   CREATE FUNCTION orders_stamp() RETURNS trigger LANGUAGE plpgsql AS
--     $$ BEGIN NEW.stamp := clock.read_stamp(); RETURN NEW; END $$;
--   CREATE TRIGGER stamp BEFORE INSERT OR UPDATE ON orders
--     FOR EACH ROW EXECUTE FUNCTION orders_stamp();
--
-- Requires PostgreSQL 14.

-- The clock has one row: the primary key and the check allow no second one.
CREATE TABLE read_clock (
    one boolean PRIMARY KEY DEFAULT true CHECK (one),
    -- added to each transaction id; the limit keeps the sum in a bigint
    base bigint NOT NULL DEFAULT 0 CHECK (base BETWEEN 0 AND 4611686018427387904),
    -- the history that the stamps and the bounds belong to
    generation uuid NOT NULL DEFAULT gen_random_uuid()
);
INSERT INTO read_clock DEFAULT VALUES;

-- read_marker answers the marker of a read that starts now: the generation
-- and the lower bound of the stamps that the read does not see. It is STABLE:
-- it reads the snapshot of the query that calls it, so a query can take the
-- bound and the rows from one snapshot. SmoothDB calls it in a statement of
-- its own, before the rows.
CREATE FUNCTION read_marker() RETURNS text
    LANGUAGE sql STABLE SECURITY DEFINER
    RETURN (SELECT c.generation::text || '.' ||
                   (c.base + pg_snapshot_xmin(pg_current_snapshot())::text::bigint)::text
            FROM read_clock c);
REVOKE EXECUTE ON FUNCTION read_marker() FROM PUBLIC;

-- read_stamp answers the stamp of a write of the current transaction.
CREATE FUNCTION read_stamp() RETURNS bigint
    LANGUAGE sql SECURITY DEFINER
    RETURN (SELECT c.base + pg_current_xact_id()::text::bigint FROM read_clock c);

-- read_stamp(previous) answers the stamp for a column that also counts the
-- changes of its row: the result is above the previous value of the column
-- and never below the plain stamp. A null previous value is a new row.
CREATE FUNCTION read_stamp(previous bigint) RETURNS bigint
    LANGUAGE sql SECURITY DEFINER
    RETURN (SELECT greatest(previous + 1, c.base + pg_current_xact_id()::text::bigint)
            FROM read_clock c);

-- read_clock_reset starts a new history after a restore: transaction ids
-- start again, so a new stamp can be below an old stamp or an old bound.
-- With the traffic stopped, pass in above the highest stamp and the highest
-- stored bound of the restored data. The base rises so that every new stamp
-- is above that value, and the generation changes. A client that holds a
-- marker of another generation must read everything again, without the filter.
-- The constraints of the clock refuse a null, negative or too high value, and
-- the clock stays as it was. A clock that lost its row gets a new one.
CREATE FUNCTION read_clock_reset(above bigint) RETURNS read_clock
    LANGUAGE sql SECURITY DEFINER
    BEGIN ATOMIC
        INSERT INTO read_clock AS c (base) VALUES (above)
        ON CONFLICT (one) DO UPDATE
            SET base = greatest(c.base + 1, excluded.base), generation = gen_random_uuid()
        RETURNING *;
    END;
REVOKE EXECUTE ON FUNCTION read_clock_reset(bigint) FROM PUBLIC;
