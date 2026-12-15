# Change Log

## 0.13.0 - 2026-12-15

**PostgREST 16.4 spec cases: 1541 run, 429 skipped (78.2%)**

### Upgrade notes
Check these settings before you start the new version. Each one is also in the lists below.
* **Admin routes** — set `AdminRoles` to the roles that use `/admin`; the default `[]` refuses every role.
* **JWT secret** — the server does not start with a `JWTSecret` shorter than 32 characters.
* **Pools** — the defaults are now 0 to 10 connections per pool, with a 30 second idle time; set `Database.MinPoolConnections` and `Database.MaxPoolConnections` to keep other values.
* **db login** — `/token` in `"db"` mode refuses a login that PostgreSQL does not check with a password; `LoginAllowTrust` accepts it.
* **CONNECT privilege** — a role without `CONNECT` on a database gets 403 on that database.
* **Error bodies** — errors have the PostgREST body and codes, and some statuses changed: an unknown table or function is 404.
* **Embeds** — an embed named by a column or a constraint, with no table name, can now answer 300 or 400; name the table and add a hint.

### Added
* **PostgREST error body** — errors answer `{code, details, hint, message}` with PostgREST's PGRST codes, messages, `Proxy-Status` and "Perhaps you meant" hints; the `subsystem` and `position` keys are removed.
* **PUT** — PUT upserts the single row that its primary key filters address, as in PostgREST.
* **Write response headers** — writes send `Preference-Applied`, PATCH reports its rows in `Content-Range`, and `return=headers-only` answers a `Location` header.
* **RPC parameters** — VARIADIC, a single unnamed parameter that takes the whole body, an empty body that calls the function with no argument, and `fts(lang)` on GET.
* **Record results** — functions that return `record` or `setof record` answer as PostgREST, through `pgrst_scalar`.
* **Query plans** — `Accept: application/vnd.pgrst.plan` answers the EXPLAIN of a read, write or call, with its `for` and `options`; `Database.PlanEnabled` turns it on (off by default, on with `SMOOTHDB_DEBUG`).
* **Explain in the Data area** — an Explain panel shows the plan of the grid's request as a tree, with the time of each node, estimate errors and hints, and the text and JSON plans.
* **Content-Profile on responses** — a response with a body names its schema when the request selects one or more than one schema is exposed.

* **Read markers** — `Prefer: read-marker` on a GET of a table or a view answers in `Read-Marker` where the next incremental read starts; SmoothDB takes it from the function of `Database.ReadMarkerFunction` before it reads the rows. `misc/read_marker.sql` installs a clock on PostgreSQL's transaction ids, with the stamps of the writes and the reset after a restore. Off by default.
* **ErrorVerbosity** — `normal` (the default), `verbose` or `minimal`; `minimal` writes only code and message, as PostgREST's `client-error-verbosity = minimal`, and `VerboseErrors: true` is an alias of `verbose`.

### Changed
* **RETURNS void answers 204** — with no body and no Content-Type.
* **PostgREST statuses** — an unknown table or function is 404 PGRST205/PGRST202, an ambiguous embed 300, SQLSTATE class XX 500, an unsupported input Content-Type 400 PGRST102, and 409 on duplicate objects only on `/admin`.
* **limit and offset as PostgREST** — a value that is not an integer is ignored, the range is intersected as in PostgREST (416 PGRST103), and a value beyond 64 bits is 22003.
* **Single object on writes and calls** — `vnd.pgrst.object` refuses zero or many rows with 406 PGRST116 and rolls the write back, also without `return=representation`.
* **Upsert status** — a merge-duplicates insert that creates no row answers 200; `POST []` runs the insert.
* **Spaces in logic trees** — `and ( … )` and `or ( … )` with spaces before the parenthesis are accepted, as in PostgREST.
* **Invalid paths** — a path with more segments than a table or `/rpc/name` answers 404 PGRST125, after the token check and with no connection.
* **PGRST205 and PGRST202 after PostgreSQL** — smoothdb decides them only after PostgreSQL fails, so a table or function created after the schema cache load still works (PostgREST answers from its cache alone).
* **AdminRoles** — only the roles in `AdminRoles` (`SMOOTHDB_ADMIN_ROLES`) may use the admin routes, `"*"` for every role; the default `[]` refuses all of them, and `SMOOTHDB_DEBUG` sets `["*"]`.
* **One statement per admin DDL** — a raw SQL field of the admin API (view definition, column type or default, policy expression, function return type) with a second statement answers 400; before, the second statement ran and could switch role.
* **Container image** — `misc/Dockerfile` builds an image that holds only the binary, runs as a non-root user and reads its configuration from the environment or `/data`; a `.dockerignore` keeps local configuration, keys, logs and `.git` out of the build context. `misc/Dockerfile.aws`, `misc/start.sh` and `misc/fly.toml` are removed.
* **db login checks the password** — `/token` in `"db"` mode issues a token only when PostgreSQL asked for a password, and refuses an empty password and the authenticator; `LoginAllowTrust` (set by `SMOOTHDB_DEBUG`) accepts trust for development. Before, trust authentication gave a token for any role with any password.
* **CONNECT privilege** — a request whose role has no `CONNECT` on its database answers 403 (42501), or 401 when anonymous; a `REVOKE` takes effect at the next schema cache reload, and template databases are not served.
* **System schemas are not exposed by default** — with no `Database.ExposedSchemas`, a Profile header that names `pg_*` or `information_schema` answers 406 PGRST106; before, `pg_catalog.query_to_xml` ran any SQL from a request. As in PostgREST, the server does not start when the list names `pg_catalog` or `information_schema`.
* **JWT secret length** — as in PostgREST, the server does not start with a passphrase `JWTSecret` shorter than 32 characters; `SMOOTHDB_DEBUG` accepts a shorter one.
* **via tables without a dot** — a `via()` edge table with a dot in its name answers 400 PGRST100; before, the dotted name could reach a relation outside the request schema.
* **Pool defaults as PostgREST** — `Database.MinPoolConnections` now defaults to 0 (was 10) and `Database.MaxPoolConnections` to 10 (was 100), and the new `Database.PoolMaxIdleTime` (30 seconds) and `Database.PoolMaxLifetime` (1800 seconds, was the pgx default of 1 hour) close idle and old connections, so a database that nothing uses holds no connection; set the old values in the configuration to keep the old behaviour.
* **Embeds named by a column or constraint** — they select relationships as PostgREST does, so an ambiguous name answers 300 and a name of the other side answers 400 instead of the first match.
* **Constraint hints on a self-relationship** — an embed of a table or view into itself with a constraint name as the hint answers 400 PGRST200, as in PostgREST; a hint by the referencing column works as before.

### Fixed
* **String literals with a backslash** — JSON path keys, full-text search configurations and admin comments with a backslash are written as `E''` literals, which read back the same with `standard_conforming_strings` off.
* **Escaped type names in JSON and CSV** — composite attribute names and enum labels with a quote, a backslash, a comma or a line break no longer break the body.
* **Database activation errors** — a request to a database that cannot be activated answers 404 `database "x" not found`; the cause goes only to the details of verbose errors.
* **Schema reload during an activation** — a `reload schema` notification that arrives while a database activates no longer stops the server.
* **Schema reload after a reconnect** — the notification listener reloads all schemas after it reconnects, so a notification sent while it had no connection is not lost.
* **Views that select a foreign key column twice** — such a view gets one relationship for each of its columns, as in PostgREST; before it got none, and an embed through it answered 400.

## 0.12.0 - 2026-11-13

**PostgREST 16.4 spec cases: 1098 run, 528 skipped (67.5%)**

### Added
* **New web UI** — a login page, a Data area to browse, filter and edit rows, with typed filters, related columns and a record panel, and an Admin area rebuilt on one side panel, with guided forms for constraints, views, functions, policies and grants; the server writes its login mode and base URLs into the UI page.
* **Admin functions** — create or replace a function with its volatility, strictness and security, and drop one overload with `?args=`.
* **Admin views** — replace a view, change its name, owner or schema with PATCH, and drop a materialized view.
* **Admin policy PATCH** — change the name, roles, `USING` and `WITH CHECK` of a policy.
* **Column `typedef`** — the admin column list gives the full type with its modifier, such as `numeric(10,2)`.

### Fixed
* **`$info` describes only exposed tables** — `GET /api/<db>/$info/:table` refuses a schema that is not exposed with a 406, as the other routes do.
* **CSV arrays and composites as PostgreSQL writes them** — an array or a composite column is PostgreSQL's literal (`"{1,2,3}"`, `"(1,""a b"")"`) in one quoted field, as in PostgREST, instead of unquoted JSON that split the row.
* **float8 in plain notation up to 1e15** — `1234567` instead of `1.234567e+06`, as `to_json` writes it.
* **Writes refuse the filters they do not apply** — a PATCH or DELETE with a filter on an embed it does not select, or with `start.`/`recurse.`, is a 400 (PGRST108 in PostgREST): it used to drop the filter and write every row.
* **The transaction ends before the response** — a write's COMMIT runs before its status is sent, so a COMMIT that fails (a deferred constraint) answers its error instead of a 2xx, as in PostgREST.
* **A failed representation rolls the write back** — with `TransactionMode: "none"` a write with `return=representation` runs in a transaction, so a refused representation (406) leaves the rows unchanged.
* **Admin DDL follows the request transaction** — the multi-statement `/admin` helpers use a savepoint, so `rollback` modes undo them and the request keeps its role.
* **The API root lists one schema** — `GET /api/<db>/` lists the `Accept-Profile` or default schema and refuses a schema that is not exposed with a 406.
* **Trailing and malformed query parameters** — input left after a `select`, `order`, logic tree, `in`/`any` list, `columns` or `on_conflict` is a 400 instead of being dropped.
* **Filter keywords are bound** — as in PostgREST, only the operand of `is` is a keyword: `eq.null` compares against the string, and is a 400 (`22P02`) on a non-text column.
* **Query builder correctness** — embed filter values are bound, `"a.b"` is one column at every level, a request builds the same SQL twice, and a recursive select keeps its values intact.
* **Intervals, timestamps and multi-dimensional arrays as `to_json` writes them** — intervals are PostgreSQL's own text, a `timestamp` has no `Z`, and `int[][]` is nested arrays.
* **Embeds resolve the same way on every schema load** — relationships are built in a fixed order, and a relationship to a schema that is not exposed is dropped, as PostgREST's `removeInternal`.
* **Admin grants** — the table routes accept tables, column grants apply and show in the list, and the schema and function grants are readable.
* **Admin policies** — the command must be one of PostgreSQL's, and the schema comes from the profile header.
* **Admin names and status codes** — a dotted path segment is one object name, a table rename answers with the new name, and a table PATCH answers 200.

### Changed
* **The UI needs no anonymous access** — with `LoginMode` `"db"` or `"gotrue"` it shows a login page; `AllowAnon` is needed only to use it without a login.

## 0.11.0 - 2026-11-04

**PostgREST 16.4 spec cases: 1091 run, 532 skipped (67.2%)**, the first count: until now the cases smoothdb did not pass were comments, invisible to the suite (see test/postgrest/README.md).

### Added
* **Role settings and pool acquisition timeout** — the impersonated role's `ALTER ROLE ... SET` settings (`statement_timeout`, isolation, ...) apply to its requests (a `DateStyle` keeps ISO output), and a request waits at most `Database.PoolAcquisitionTimeout` seconds (default 10) for a connection before a 504 `PGRST003`, as in PostgREST.
* **JWT claims as in PostgREST** — `JWTRoleClaimKey` (a subset of PostgREST's JSONPath, the rest refused at startup; the default one with `LoginMode: "db"`), `JWTAud` and `JWTSecretIsBase64`; `exp`, `nbf` and `iat` are checked with a 30 s clock skew and PostgREST's error messages.
* **JWK set verification** — `JWTKeys` verifies tokens against a key catalog by `kid`, HS256 and ES256 at once; `JWTSecret` also takes a JWK or a JWK set, as in PostgREST.
* **`Database.MaxRows`** (`SMOOTHDB_DATABASE_MAX_ROWS`) — PostgREST's `db-max-rows`: caps the rows of a read and of each to-many embed, not the count nor a write's representation; unset by default.

### Fixed
* **Pooled connections keep nothing of a request** — the role, claims, access mode and role settings of a request are transaction-local, as in PostgREST, or reset when the connection goes back to the pool: the next user of the connection (the schema reload, a library caller) no longer runs as the previous client.
* **Nothing a function sets survives its request** — a role, claims or session authorization a function sets session-level no longer reaches an internal user of the pool (the schema reload, `ContextWithDb`, `AcquireConnection`): the connection is cleaned first, after the request's transaction has ended.
* **Writes with a read-only authenticator** — a write begins `READ WRITE` whatever the authenticator's `default_transaction_read_only`, as in PostgREST.
* **Session watcher** — a shutdown no longer empties the sessions under the requests still running.
* **Ranged `count=exact` on `/rpc`** — a VOLATILE function runs once, as in PostgREST (it wrote twice); a STABLE or IMMUTABLE one is counted like a table.
* **Empty ranged page with `count=exact`** — answers `[]` instead of a row of nulls.
* **Order of a ranged page with `count=exact`** — the rows come straight from their `ORDER BY`, no longer read back through a join.
* **Range status with `count=exact`** — 206 whenever the page is shorter than the total (`limit`, `offset`, `POST /rpc` too), an offset alone ends the range at the last row read, and an offset past the total answers PostgREST's `PGRST103` error.
* **A first column named `__count`** — serialized like any other column in JSON and CSV, no longer taken for the total.

### Changed
* **`SessionMode` defaults to `claims`** — the verified claims are cached per token, and no connection is kept between requests.
* **Request preparation in one round trip** — on the data routes the role, claims and access mode travel with the request's first statement, in the same batch, and need no reset afterwards (`SessionMode: "none"` serves about 1.7x the requests); a request refused on its own parameters fails before the role switch, as in PostgREST.
* **Ported PostgREST spec suite** — targets PostgREST 16.4; a case smoothdb does not pass is skipped with its reason and card, and the suite prints how many run.
* **Authorization status** — as in PostgREST, `42501` is 401 for an anonymous request (with `WWW-Authenticate: Bearer`) and 403 for an authenticated one, and the auth middleware's own refusals use the API's error body, status mapping and `VerboseErrors` (a refused role switch was a 500).
* **Tokens with a `kid`** — refused against a passphrase `JWTSecret`, which is a key without `kid` as in PostgREST.
* **Go API** — `authn.MiddlewareConfig` replaces `JWTSecret()` with `JWTVerifier()` and adds `AuthErrorWriter()`; `database.HasTX` and `SessionManager.SetRetainConnections` are gone.

### Deprecated
* **`SessionMode: "role"`** — an alias of `claims`, with a warning at startup: the connection it kept on the session saved nothing measurable once the request variables travel with the first statement, and starved the requests beyond the pool size.

## 0.10.2 - 2026-10-28

### Security
* **Go 1.27.3** — fixes the standard-library vulnerabilities in net/http, crypto/x509 and crypto/tls that the 0.10.1 binaries carry.
* **`/token`** — a failed login no longer returns the database connection error (user, host, database); login calls now time out.
* **Admin column updates** — the column name is quoted in every `ALTER TABLE` statement.

### Fixed
* **Embedded `order`, `limit`, `offset`, `or`, `and` on `GET /rpc`** — no longer taken for function arguments.
* **`rel!hint!inner`** — an embed takes a hint and a join modifier together, in either order, as in PostgREST.
* **Select parsing** — leftover input is a 400 instead of being dropped; a schema-qualified cast keeps its whole name.
* **Column hints** — embed the relation they name, not another one with the same column.
* **Aggregates on `/rpc`** — group by the other selected columns.
* **jq updates** — honour `order=`, and a singular request that matches more than one row writes nothing.
* **`Range` on table writes** — ignored, as in PostgREST.
* **Admin API** — users, a single view, function deletion and named constraints work again.
* **Startup and debug routes** — the anon role is checked, startup connections are closed, and a few panics are gone (log directory, plugin type, `IsExist`); `/ui` and the pprof routes answer correctly.

### Changed
* **`POST /jq`** — authenticates without taking a database connection.
* **Column hint on a self-reference** — picks the one-to-many side, as PostgREST does.
* **Admin column rename** — the new name keeps its case.
* **Go API** — `QueryWithJSON` and `DatabaseJSONSerializer` are removed.
* **Homebrew cask** — the quarantine hook uses GoReleaser's `install_steps`.
* **Dependencies** — Go and UI dependencies updated.

## 0.10.1 - 2026-10-28

### Security
* **SQL injection through an embed label** — the lateral join of an embed is named after its label, and that name was wrapped in bare double quotes beside the quoted label: a `"` in `select=` (`?select=id,x"y:rel(name)`) broke out of the identifier into the query, for any caller including an anonymous one. The join names are now quoted like every other identifier.
* **Connections leaked by malformed or expired requests** — a `via!` filter without its list (`?x=via!)`) panicked in the parser, and the recovered panic skipped the release of the request connection, still inside its transaction: anonymous requests could drain the pool. The release now runs on a panic too, and `via!` without a list is a 400. In `SessionMode: "role"`, a request whose token expired while its session still held a connection dropped the session without releasing it; the connection now goes back to the pool.
* **Quadratic parse of quoted list elements** — an `in.()` list whose elements end inside a quoted token (`in.(x.",x.",…)`) made the parser rescan the rest of the query string for every element: seconds of CPU for a 64 KB query. Tokens are now scanned on demand, so the parse is linear (4 000 elements: 334 ms → 3.2 ms).

### Fixed
* **Keywords used as filter operators** — `not`, `start`, `after`, `recurse` and `via` as the operator of a condition (in a logic tree, or after `not.`) made the condition vanish: `or=(id.start.1,b.eq.2)` filtered on `b` alone, so a `DELETE` deleted more rows, and `not.not.5` was a SQL syntax error. They are a 400 now, as in PostgREST.
* **Non-finite numbers and timestamps on the binary path** — `float4`, `float8` and `numeric` `NaN`/`Infinity`/`-Infinity` were written as bare tokens (`NaN`, `+Inf`), invalid JSON; they are strings now, as `to_json` prints them, and PostgreSQL's text in CSV. Timestamps between 1970 and 2000 with a fractional second came out one second late, and `infinity`/`-infinity` timestamps and dates as dates in the year 294277 / 5881610.
* **`application/octet-stream` with an error after the first rows** — the error was ignored and the request answered 200 with a truncated body.
* **Concurrent first requests to a missing database** — the callers waiting on the first one got a database without a pool and panicked on their first query; they now get the error.
* **Schema cache and failed queries** — the type and column queries reported a failure while executing as a success with a partial list; `ContextWithDb` kept the connection it acquired when preparing it failed.

### Changed
* **One SQL text per `PATCH` and upsert column set** — the `SET` list and the `on_conflict` columns followed the order of a Go map, so the same request produced a different SQL text from one call to the next, and pgx prepared a statement for each (up to n! for n columns, each one an extra round trip and a row in `pg_stat_statements`). Their order is now fixed: a permuted 6-parameter statement cost 43 µs against 25 µs for a fixed one.
* **Logging level** — the logger now carries the configured level: the pgx query tracer built the event data of every query, and the HTTP logger the path of every request, even at the `info` level where both were dropped (half the per-query allocations of a traced connection).

## 0.10.0 - 2026-10-06

### Security
* **A token without a role claim never runs as the authenticator** — it ran with the pool's privileges, the hole 0.9.0 closed for anonymous requests. As in PostgREST it now runs as `Database.AnonRole`, with `request.jwt.claims` set, or is refused with 401 when anonymous access is off; an empty `role` claim is a 401.

### Fixed
* **Bulk inserts past 65 535 values** — an insert bound one parameter per value and failed with a 500 past the extended protocol's 65 535. As in PostgREST the body is now the only parameter, read with `json_to_recordset` and the cached column types, whatever its size. It is also much faster: 32 000 rows went from 1.5 s to 32 ms.
* **Insert values converted as PostgREST converts them** — the columns' input functions read the values: a JSON object reaches a composite column (it was a 500), a `json` column keeps the body's text, numbers keep their precision, and a bad value is a 400. As in PostgREST, a body key that is not a column is a 400, `[{}, {}]` inserts two default rows (it inserted one), a `null` element is refused and a `null` body inserts nothing.
* **CSV and form bodies** — converted to JSON before the insert, as PostgREST does, so their values are JSON strings or null. An empty CSV is a 400 (it was a 500). `?columns=` applies to JSON bodies only, also on `/rpc/`. A form's fields come from the body alone (URL parameters leaked into the record), and a repeated key keeps its last value.
* **`on_conflict` without a resolution** — a plain insert, as in PostgREST, and a conflict is a 409; it built an invalid `ON CONFLICT` clause.
* **`count=exact` with `!inner` embeds** — the total of a ranged request ignored them (`0-0/5` for 2 rows). It now honours them at any depth, on tables and on `/rpc/`, as PostgREST does. A `GROUP BY` is not counted, as in PostgREST.
* **Overloaded functions** — the cache kept one function per name, so a call could get another overload's response shape (invalid JSON, or `[{"t": …}]`) and its volatility. Every overload is cached now, and a call resolves by its argument names as in PostgREST; an ambiguous call is a 300, with PostgREST's message and an empty code for now.
* **Self-referencing embeds** — an embed of the same table (a tree) now gets its filters and its order, which were refused or dropped. An embedded order is keyed by its embed path, at any depth. An embed path names an embed by its select name or alias, as in PostgREST; the table or FK column are still accepted when no sibling embed has that name.
* **Column types cached schema-qualified** — read with an empty search path, as PostgREST reads them, so a type outside the request's search path resolves.

### Changed
* **Go API: `CreateRecords`** — the records are sent as JSON, with the meaning pgx gives each Go value for its column. For `json`/`jsonb`, a `string`, `[]byte` or `json.RawMessage` is the JSON itself; `json[]`, `bytea` and `driver.Valuer` values behave as with pgx. A table missing from the schema cache has its column types read on the fly. One difference remains: a JSON `null` is SQL NULL. `QueryBuilder.BuildInsert` takes the request body, and `CreateRecordsFromJSON` is new.
* **Go API: function overloads** — `SchemaInfo.GetFunction` is replaced by `FindFunction(name, keys)`, `QueryBuilder.BuildExecute` takes the resolved function, and `Function.ArgDefaults` is new.

## 0.9.1 - 2026-09-14

### Fixed
* **Columns hidden from the connecting role** — the schema cache read the columns from `information_schema.columns`, which shows a role only the tables it has a privilege on. Loaded by an authenticator that holds none and only `SET ROLE`s per request (the PostgREST deployment), the cache knew no column of any table: 0.9.0's `?columns=` check then refused every bulk insert and upsert with `PGRST204`, and a generated column went undetected. The columns come from `pg_catalog` now, whatever the role's privileges.

## 0.9.0 - 2026-09-14

### Security
* **GET and HEAD run read-only** — like PostgREST, `GET`/`HEAD` (and a `POST` calling a `STABLE`/`IMMUTABLE` function) run in a read-only transaction: a write reached that way fails inside PostgreSQL (`25006`) and is answered `405` with `Allow: POST`, while a `VOLATILE` function that only reads still answers `GET`. `DELETE`/`PATCH`/`PUT` on `/rpc/` answer `405` instead of `404`.
* **Anonymous requests never run as the authenticator** — with `AllowAnon: true` and an empty `Database.AnonRole` the request ran as the connecting role with no `SET ROLE` and no claims GUC. It is now refused with `401 "Anonymous access is disabled"`, as PostgREST does; with a configured anon role the `request.jwt.claims` GUC is set for anonymous requests too.

### Fixed
* **SQLSTATE to HTTP status** — the mapping follows PostgREST's `mapSQLtoHTTP`: an explicit list of codes and classes (foreign-key violation 409, read-only transaction 405, connection and resource errors 503, `PTxyz` chooses its status) and 400 for everything else, where a client-caused error (type mismatch, bad literal, violated constraint, `raise`) used to be a 500. The DDL "already exists" codes are 409.
* **Bulk insert with mismatched keys** — an array whose objects do not share one key set is refused with 400 (`All object keys must match`, as PostgREST) instead of silently dropping the keys the first object lacked. With `?columns=` the listed columns are inserted for every row, an absent key as NULL (it used to get the column default).
* **`order=` on writes** — `order` now orders the representation of `POST`, `PATCH` and `DELETE`, as PostgREST does since 13.0; it was parsed and dropped. `limit`/`offset` on `PATCH`/`DELETE` stay ignored like in PostgREST, which dropped limited updates in the same release.
* **Generated columns** — `attgenerated` is introspected: `$info` and the admin column listing report `"generated"` and `"readonly": true`, and writing such a column is refused with 400 and PostgreSQL's message (`428C9`) instead of a 500, as PostgREST does.
* **Filter values with dots, commas and quotes** — a value was cut at the second dot or at the first comma, colon or quote (`?ver=eq.1.2.3` filtered on `1.2`). As in PostgREST a top-level value now runs to the end of the parameter, and inside `in.()` and logic trees to the next separator unless quoted; `?col=eq.` matches the empty string and `?col=eq` is a 400. Quoting a top-level value (`eq."a,b"`) keeps working, a smoothdb leniency.
* **Malformed requests answer what PostgREST answers** — a filter on a relation that is not embedded in the request, or does not exist (`?nonexistent.id=eq.1`, `projects.tasks2.name=…` with `tasks2` not selected), was silently dropped and the request answered as if it were not there; it is now a 400 naming the relation (PostgREST `PGRST108`), on writes too when a representation is requested. `?columns=` naming a column the table does not have is a 400 (`PGRST204`) instead of a PostgreSQL syntax error, and `?columns=` that leaves nothing of a `PATCH` body to set is a no-op instead of an `UPDATE` with an empty `SET`, so a `PATCH` on a missing table answers 404 whatever the columns. A `PATCH` body with more than one object is a 400 with a message (it was a nil dereference, recovered as 500); an unknown embed in the `select` of a write's representation is refused as on a `GET` instead of running a broken statement.
* **`in.(a."b,c",d)`** — a quote after a dot inside an unquoted element opened a quoted token that swallowed the comma, and the list was refused with 400; as in PostgREST a quote only opens at the start of an element, so this is `a."b`, `c"`, `d`.
* **Wire formats** — `bytea`, `inet`, `cidr`, `macaddr`, `time`, `bit`, the geometric types, `tid`/`xid`, `tsvector`, `xml` and their arrays came out as raw binary bytes. The serializers now dispatch on the wire format of each column, request such types in text and print them as `to_json` does (`bytea` as the `\x` hex string); text-format arrays and composites are parsed into JSON arrays and objects (this also fixes arrays of enums), a domain prints as its base type, an unknown binary type is refused instead of copied through, `DateStyle` is pinned to ISO, and an `application/octet-stream` download of a `bytea` still returns the bytes.
* **Ranges and multiranges** — `empty` and unbounded ranges crashed the serializer (a 406 with an empty body), `daterange`/`tsrange`/`tstzrange` came out as invalid JSON, multiranges failed on a nil subtype. Every range and multirange type is now sent in text and returned as PostgreSQL's own string (`"[2024-01-01,2024-06-01)"`, `"{[1,3),[5,7)}"`), exactly as PostgREST returns it.
* **Stale plans after a migration** — the schema reload (the `reload schema` notify) now resets the connection pool as well, as PostgREST does: a view recreated with other columns, or a column added to a table read with `RETURNING *`, no longer answers `0A000` "cached plan must not change result type" once per pooled connection until a restart.
* **`via()` walks enumerated paths, not nodes** — the recursive CTE carried the whole row plus a key array and materialised every simple path (797,161 rows and 791 ms for 490 nodes on a 650-node DAG); it now carries `(node, depth)`, dedups with `UNION` and joins the table back: 1 ms for the same walk, `via!both` joins the edges as a derived table, and a walk over a table with a `json`, `xml` or `point` column no longer fails. `__path` is a selectable pseudo-column (on `via` it restores the path-enumerating shape, documented as exponential), ordering by an unselected `__depth` no longer leaks it, and a `__depth` filter sees the node's shortest depth.

### Added
* **`Database.ExposedSchemas`** — the schemas a request may select with `Accept-Profile`/`Content-Profile`, the first being the default (PostgREST's `db-schemas`): a header naming another schema answers 406 with the exposed list as hint (`PGRST106`), before any SQL. Unset, every schema stays reachable as before, and the default is the first of `SchemaSearchPath`, which keeps meaning only the connection's search path (PostgREST's `db-extra-search-path`).
* **Server version** — `SchemaInfo.ServerVersion` (`server_version_num`) and `ServerAtLeast(N)` for version-gated features; startup logs the PostgreSQL version and, like PostgREST, refuses a server older than 14.

### Changed
* **Homebrew: a Cask instead of a Formula** — GoReleaser deprecated formulas of pre-built binaries, so `sted/tap` now publishes `smoothdb` as a Cask, on Linux too. `brew update` finds an installed formula in the tap's `tap_migrations.json` and moves it to the cask: by itself up to Homebrew 6, while Homebrew 7, which loads a third-party cask only once trusted, prints the commands to run (`brew uninstall --formula smoothdb`, `brew trust --cask sted/tap/smoothdb`, `brew install --cask sted/tap/smoothdb`). The binaries are not notarized: the cask clears the quarantine flag Homebrew sets on a cask download (a formula download never had it).
* **Go 1.27** — the modules and the release binaries are built with Go 1.27.1; plugins must be built with the same toolchain.

## 0.8.3 - 2026-09-05

### Security
* **Schema owner quoting** — `CREATE SCHEMA … AUTHORIZATION <owner>` interpolated the owner verbatim; it is now quoted as an identifier like every other DDL name. Reachable only by a caller who already holds DDL privileges, but it was the last unquoted DDL sink from the last review.
* **Bearer tokens with no secret** — with `LoginMode: "none"` the server may run without a `JWTSecret`, and a bearer token was then verified against the empty HMAC key, which anyone can sign with. Such a token is now refused with 401.
* **`VerboseErrors` defaults to false** — database error hints and details help fingerprint the schema, so they are now opt-in. Deployments that relied on the old default must set `VerboseErrors: true` explicitly.
* **jq caps** — a single jq evaluation output is now capped at `JQ.MaxOutputBytes` (default 1 MiB), and a whole `POST /jq` batch runs under one wall-clock budget, `JQ.BatchTimeout` (default 2 s): items left when it is spent are answered with a per-item error instead of being evaluated, so 200 evals at the per-evaluation timeout can no longer hold a request for 50 seconds. Memory during an evaluation is still not accounted for (gojq has no allocation cap); bound the process with `GOMEMLIMIT` where that matters.
* **`/token` rate limit** — the unauthenticated login route now has a per-client-address token bucket, `LoginRateLimit` attempts per minute (default 30, 0 disables), answering `429` with `Retry-After` beyond that, and its body is capped by `RequestMaxBytes` like every other route (it sits outside the standard middleware and was previously capped only by the HTTP library's 1 MB reader).
* **Session cache** (`SessionMode` other than `none`, the default is `role`) — three defects fixed. A session was created before the token was verified and survived a failed request: the next request with the same token found it, skipped verification and ran with nil claims (a panic, answered 500) or, for a valid token naming a missing database, against the main database. A session hit never re-checked the token expiry, so an expired token kept working as long as one request every five seconds kept the session warm. The session map had no bound. Half-built and expired sessions are now dropped, expiry is checked on every hit, and beyond `MaxSessions` (default 10000) a request runs without a session.

### Added
* `SessionMode: "claims"` caches the verified claims like `role` but returns the database connection to the pool at the end of every request. With `role` and `TransactionMode: "none"` the connection stays attached to the session for about a second after each request, so pool demand tracks active sessions rather than in-flight queries (measured on CollHub: 40 users against a 20-connection pool pushed p95 latency to 2.6 s while the SQL ran in 0.4 ms). `claims` keeps the verification cache without that retention. The default stays `role`.

### Fixed
* **`RequestMaxBytes: 0`** did the opposite of its documentation: `MaxBytesReader(0)` fails on the first byte, so 0 blocked every request body instead of lifting the limit. A non-positive value now means unlimited, as the comment, the README and the startup warning already said.
* **`is.null` on a JSON path** — `?col->>k=is.null` (and `is.not_null`, `is.true`, `is.false`, `is.unknown`, `not.is.*`) reached Postgres as `col->>'k' IS $1` and failed with 42601 as a 500, because the keyword literal was bound as a parameter whenever the field carried a JSON path. The `IS` keywords now stay literal on JSON paths too; every other operator on a JSON path keeps binding its value, so `->>k=eq.null` still compares against the string, as PostgREST does. The operand of `is` is also checked when quoted: `is."foo"` (and `is."null"`) used to skip the keyword check and reach Postgres as `IS foo`; like PostgREST, it is now a 400.
* **Dotted source names** — a request whose table or function segment contains a dot (`GET /api/db/doc.derived.member_choices`) is now refused by the request parser with a 400 before any SQL runs. The name is schema-qualified and quoted by splitting on dots, so it reached Postgres as `"public"."doc"."derived"."member_choices"` and came back as a 500 (`42601`, improper qualified name) after a prepare, a query and a rollback per request — a misbehaving client on devtest produced 25,000 of them in four days. The error names the offending segment and points at the `Accept-Profile`/`Content-Profile` header for schema selection.

## 0.8.2 - 2026-08-08

### Security
* **`::cast` injection** — cast targets in `select` are validated at parse time and rejected with 400 otherwise; a cast can't be a bind parameter, so it was interpolated verbatim and could alter the SELECT (reachable by any role that can read).
* **DDL quoting** — quote the remaining `CREATE`/`ALTER DATABASE` identifiers, and whitelist grant/revoke verbs and object types instead of interpolating them.

### Added
* Shutdown now waits for in-flight requests to complete; the wait was previously hardcoded to 1 second, so every restart killed any request slower than that. The new `GracefulShutdownTimeout` config key (seconds, default 0 = wait until done) bounds the wait for deployments that want a hard cap below their supervisor's stop grace period. A second signal during the wait forces an immediate exit, and `Shutdown()` is now idempotent.
* `/ready` now also answers for the database, not just for the process: it takes a connection from the main pool and pings it, bounded at 2 seconds, and reports `503 {"status":"unavailable","reason":"database"}` when it cannot. An instance whose pool hands out no connection serves nothing, yet previously still reported ready, so no orchestrator ever replaced it. `/live` stays unconditional — a database outage must not get the process killed.
* `/ready` now reports `503 {"status":"draining"}` as soon as a graceful shutdown begins, while `/live` keeps answering 200 until the process exits — the standard probe contract for zero-downtime rolling deploys. The new `DrainDelay` config key (seconds, default 0 = disabled) keeps the listener serving for that long after readiness flips, giving load balancers time to deregister the instance before it stops accepting connections. The delay applies to SIGTERM only; an interactive Ctrl-C (SIGINT) shuts down immediately, and a second signal during the window skips it.

### Fixed
* **Mutations with an embed** — a write whose `select` carries an embedded resource failed with `42702` (ambiguous column). With embeds the `RETURNING` clause feeds the `_source` CTE, which the outer select reads by column name, so a formatted or repeated foreign-key column made those references ambiguous; each base column is now exposed once, raw, and a star subsumes them all.
* **PostgreSQL 18** — grants and constraints introspection work again on PG 17 and 18: the `MAINTAIN` privilege letter is accepted (and an unknown letter is now named in the error), and the constraints query skips `contype = 'n'` rows, which PG 18 materializes in `pg_constraint` for `NOT NULL`, so column introspection stays identical across versions.
* **Connection leak on a failed acquire** — a request that failed after taking a pool connection returned without giving it back, because the release runs only on the success path. The ordinary way in is a client hanging up while the role is being set, which fails `SET ROLE` with a canceled context. Each occurrence lost a pool slot for good and left the session marked in use, so after `MaxPoolConnections` such requests the instance served nothing at all: every further request waited in `Acquire` until its own deadline while Postgres sat idle.
* Schema cache held in an atomic pointer (was a data race on reload).
* Serializers return an error on a malformed wire buffer or a type/dimension mismatch instead of panicking or silently misparsing.
* `limit`/`offset` reject non-integer or negative values (was a silent `LIMIT 0`).
* `*`→`%` wildcard rewrite scoped to `like`/`ilike` (was applied to every value).
* Boolean-filter nesting capped at 100 levels (stack-overflow DoS).
* Invalid grant input returns 400 instead of 500.
* Session watcher no longer deadlocks when paused.
* **SIGTERM** — the server now shuts down gracefully on SIGTERM (the default stop signal of Docker, Kubernetes and systemd), not only on SIGINT/Ctrl-C. A raw SIGTERM previously terminated the process immediately, cutting in-flight requests and resetting database connections.
* **Exit status** — a graceful shutdown now exits with status 0; it previously exited 1, which supervisors interpret as a crash.
* **Database connections on shutdown** — connection pools and the notification listener's dedicated connection are now closed after the HTTP server drains, so Postgres sees clean disconnects instead of connection resets on every stop. `NotificationListener.Stop()` now interrupts a pending `WaitForNotification` and waits for the listener goroutine to exit before returning.

## 0.8.1 - 2026-07-08

### Security
* **SQL injection** — closed four sinks where request tokens were interpolated into SQL with bare quotes instead of being escaped/parameterized (a backslash escape in the parser let a client smuggle a literal `'`/`"`): the `select` alias, embedded-resource filter values, full-text-search config arguments, and JSON-path members. Top-level filter values and identifiers were already parameterized and unaffected.
* **`SET ROLE`** — the JWT `role` claim is now quoted as an identifier so it cannot break out of the statement.
* **Empty JWT secret** — the server now refuses to start when authentication is enabled and `JWTSecret` is empty (an empty HMAC key lets anyone forge tokens); previously only a warning. Debug mode auto-generates a random secret.
* **TLS fail-closed** — a configured certificate that fails to load is now a fatal startup error instead of silently serving plaintext HTTP.
* **Config file permissions** — written `0600` (was `0777`), since it holds the JWT secret and the database password.

## 0.8.0 - 2026-07-07

### Added
* Generic jq support via [gojq](https://github.com/itchyny/gojq), disabled by default (`JQ.Enabled`). Evaluation is bounded: no I/O, per-evaluation timeout (`JQ.Timeout`), program size cap (`JQ.MaxProgramBytes`), compiled-program LRU cache (`JQ.CacheEntries`), and an exactly-one-output convention. Three surfaces over one shared core (new `jqeval` package):
  * **jq updates**: `PATCH /table?filters&jq=<program>` performs an atomic read-modify-write of the matched rows — rows are selected `FOR UPDATE` inside the request transaction, each row is fed to the program, and its object output becomes that row's `UPDATE ... SET`. All-or-nothing, capped by `JQ.MaxUpdateRows`; RLS and triggers apply unchanged. The program can also be sent as the raw request body with `Content-Type: application/vnd.smoothdb.jq`
  * **Response transforms**: `jq=` on table reads and RPC calls transforms the JSON response body; `Content-Range`/count headers reflect the pre-transform result set
  * **`POST /jq`**: standalone batch evaluation endpoint with per-item errors and `parse_only` compile-checking for authoring-time validation
  * `jq_args=` (URL-encoded JSON object) binds values as jq variables on both updates and transforms

## 0.7.2 - 2026-06-30

### Added
* `recurse!up` operator for single-table recursion — walks the FK toward ancestors instead of descendants (e.g. `parent_id=recurse!up.all` returns a node's ancestor chain). Rejected with `via()`, where the same reversal is done by swapping the edge columns.

### Fixed
* Ordering a `via()` recursive query by `__depth` without selecting it no longer 500s with "ORDER BY expressions must appear in select list"; `__depth` is now surfaced in the projection and routed through the min-depth dedup wrapper.

## 0.7.1 - 2026-06-18

### Fixed
* Computed-relationship embeds (a function of the parent row, e.g. `labels_objects(document)`) now compose with single-table recursion — they previously failed with `column "<table>" does not exist` because the function's row argument wasn't repointed to the recursive CTE. Plain FK and spread embeds were unaffected.

## 0.7.0 - 2026-06-15

### Added
* `__depth` selectable pseudo-column on recursive queries — reports each row's traversal depth (seed = 0); in `via` mode it reports the shallowest depth at which a node is reached
* `walk.` filter prefix to prune the traversal — skips a non-matching node and everything beyond it
* Bidirectional graph traversal with `via!both(src,dst)` — follows edges in either direction
* Resource embedding now composes with single-table recursion (not supported together with `via()` traversal)

### Changed
* **Breaking:** plain filters on recursive queries now filter the *result* instead of pruning the traversal; the previous prune-the-walk behavior is now opt-in via the `walk.` prefix

## 0.6.1 - 2026-06-12

### Fixed
* JSONB filter behavior now matches PostgREST (#19): JSON-path filters with quoted string values, containment against JSON string arrays, and whole-column JSONB equality/inequality

### Improved
* Improved release process (goreleaser config and `make release` target)
* Updated Go and UI dependencies

## 0.6.0 - 2026-04-17

### Added
* Configurable JWT token expiry (`TokenExpiry` config, default 24h)
* Configurable error verbosity (`VerboseErrors` config, default true) to control whether database hints/details are returned to clients
* Security headers middleware (`X-Content-Type-Options`, `X-Frame-Options`, `Strict-Transport-Security`)
* Config startup validations: warn on empty JWT secret, reject CORS credentials with wildcard origins, warn on unlimited request body size

### Fixed
* Fixed parallel test suites port collision (postgrest suite moved to port 8084)
* SQL injection in `GetPolicies`, `GetDatabasePrivileges`, and `GetPrivileges` — switched from string concatenation to parameterized queries
* JWT algorithm validation now pinned to HS256 (was accepting any HMAC variant)
* CORS default changed from wildcard `*` to empty (must be explicitly configured)
* CORS allowed headers restricted to specific list instead of wildcard
* Admin `/sessions` endpoint now requires authentication
* TLS minimum version enforced to TLS 1.2
* Session keys now use SHA-256 hash instead of raw token strings
* Removed hardcoded JWT secret from sample config
* RPC calls now emit named parameters in a deterministic order (function-signature order, falling back to alphabetical), so `pg_stat_statements` aggregates identical calls under a single `queryid` instead of one per JSON key permutation
* M2M view relationship synthesis now deterministically prefers view junctions over base-table junctions (fixes a flaky "permission denied" error when the base junction lived in a schema the caller lacked USAGE on)

### Improved
* Session improvements and tests

## 0.5.0 - 2026-04-01

### Added
* Support for recursive queries
* Support for any/all operator modifiers on eq, like, ilike, gt, gte, lt, lte, match, imatch (e.g. `last_name=like(any).{O*,P*}`)
* Support for `is.not_null` filter value (and `not.is.not_null`, case-insensitive)
* Support for `isdistinct` operator (`IS DISTINCT FROM`)
* Support for full-text search on text and jsonb columns (auto `to_tsvector()` wrapping)
* Resource embedding with views and materialized views (including chained views, aliased columns, M2M through view junctions)


## 0.4.1 - 2026-03-18

### Added
* Support for setting and retrieving comments on tables and columns via the DDL Admin API

### Fixes
* Fixed incorrect native type casting for boolean and null values when filtering JSONB via `->` operator
* Fixed table creation in non-default schema returning 404
* Fixed owner change ordering in table creation and update (owner is now set last to avoid permission errors)


## 0.4.0 - 2026-02-23

### Added
* Support for Computed Relationships (table-returning functions as virtual relationships)
* Support filtering embedded resources by FK column name (e.g. `client_id.id=eq.1`)
* Related orders: order parent rows by columns in to-one embedded resources (e.g. `order=clients(name).desc`)

### Fixes
* Fixed serialization bugs for composite and unrecognized types
* Fixed CI race condition

## 0.3.0 - 2025-05-05

### Added
* Schema Cache Reload via PostgreSQL NOTIFY
* Route for listing columns in /api (eg /api/db/$info/table)
* Server version in the HTTP header
* CORS environment variables
* Health endpoints

## 0.2.12 - 2025-04-15

### Added
* Route for listing tables in /api
* Disambigue embedded resources by fk contraints; hints by fk and related cols; !left; tests
* Support comma-separated Prefer values

### Fixes
* Fix for 32bit arch
* Dependencies

## 0.2.11 - 2024-11-25

### Added
* Login route
* Env variable for JWT secret
* Support for Char and UUID types
* Flexible JWT claims

### Fixes
* Support quotes on columns and on_conflict fields
* Fixes on array serialization
* Fields in JSON struct for errors in lowercase

## 0.2.10 - 2024-10-10

### Fixes
* Possible loop in the parser with invalid select list
* Small refactoring for UI code
* Dependencies updates

## 0.2.9 - 2024-08-04

### Fixes
* Better docs for installing and some other minor fixes

## 0.2.8 - 2024-08-03

### Added
* Using goreleaser to publish binaries and support homebrew, still experimental

## 0.2.7 - 2024-07-11

### Added
* Admin UI, first steps
* Plugins, first experimental release
* Create db with owner
* Roles and Databases update
* count=exact and tests
* Separate pretty and color log configuration
* Explicit schema
* Schema for DDL operations as header

### Fixes
* Some fixes to logging

## 0.2.6 - 2024-04-15

### Added
* Support for application/octet-stream in input and output
* Support for HEAD calls
* Configuration for ReadTimeout, WriteTimeout and RequestMaxBytes

### Fixed
* Possible panic on logging

## 0.2.5 - 2024-04-01

### Added
* CSV as input and output
* Support for application/x-www-form-urlencoded input data
* Support for Date Postgres type

### Fixed
* Fix table columns quoting
* Fix json keys quoting (allow names with ")
* Fix to properly order function args when getting function info

## 0.2.4 - 2024-03-19

### Added
* Support for Range header
* Functions with GET
* Support for domain types for functions
* Better quoting to prevent SQL injection
* Concept of main database, no more special dbe pool
* Accept empty IN clauses 

### Fixed
* Logging.FileLogging config was not effective
