package database

import (
	"context"
	"fmt"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DatabaseInfo struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
}

type DatabaseUpdate struct {
	Name  *string `json:"name"`
	Owner *string `json:"owner"`
}

// textFormatOnlyTypes are the types pgx would request in binary format but
// the serializers only read as text (the wire-format rule is documented on
// JSONSerializer). AfterConnect re-registers each of them on every connection
// with a TextFormatOnlyCodec around its default codec, so the server sends
// PostgreSQL's text form of the value and the serializer passes it through as
// to_json would print it; Scan keeps working through the text path of the
// original codec. The array of each type is listed too: an array codec
// captures its element type when pgx builds its default map, so it keeps
// preferring binary otherwise. A type that is neither here nor decoded by the
// serializers' binary switch fails loudly at serialization: that is where a
// new entry starts.
var textFormatOnlyTypes = []uint32{
	pgtype.ByteaOID, pgtype.ByteaArrayOID,
	pgtype.QCharOID, pgtype.QCharArrayOID, // "char"
	pgtype.InetOID, pgtype.InetArrayOID,
	pgtype.CIDROID, pgtype.CIDRArrayOID,
	pgtype.MacaddrOID, pgtype.MacaddrArrayOID,
	pgtype.Macaddr8OID, // pgx has no codec for macaddr8[]: it is text already
	pgtype.TimeOID, pgtype.TimeArrayOID,
	// interval: interval_out's text is what to_json prints, under any
	// IntervalStyle (postgres, iso_8601, ...)
	pgtype.IntervalOID, pgtype.IntervalArrayOID,
	pgtype.PointOID, pgtype.PointArrayOID,
	pgtype.LineOID, pgtype.LineArrayOID,
	pgtype.LsegOID, pgtype.LsegArrayOID,
	pgtype.BoxOID, pgtype.BoxArrayOID,
	pgtype.PathOID, pgtype.PathArrayOID,
	pgtype.PolygonOID, pgtype.PolygonArrayOID,
	pgtype.CircleOID, pgtype.CircleArrayOID,
	pgtype.BitOID, pgtype.BitArrayOID,
	pgtype.VarbitOID, pgtype.VarbitArrayOID,
	pgtype.TIDOID, pgtype.TIDArrayOID,
	pgtype.XIDOID, pgtype.XIDArrayOID,
	pgtype.CIDOID, pgtype.CIDArrayOID,
	pgtype.XID8OID, pgtype.XID8ArrayOID,
	pgtype.TSVectorOID, pgtype.TSVectorArrayOID,
	// xml prefers text on its own, but pgx's array and composite codecs pick
	// binary whenever the element supports it, and the serializers have no
	// binary xml decoder (its binary form is the text, but the switch does
	// not know that): listed so xml[] and composites with an xml field stay
	// in text.
	pgtype.XMLOID, pgtype.XMLArrayOID,
	// record: the value of a function that returns record, in CSV (JSON
	// reads it through to_json, see BuildExecute). Its binary form has no
	// field names, and its text is what PostgREST's CSV carries.
	pgtype.RecordOID,
	// The builtin ranges: a range is one JSON string, range_out's text with
	// its quoting of the bounds (only those with a bracket, a comma, a quote,
	// a backslash or whitespace in them, a quote doubled) and PostgreSQL's
	// own text for each bound (a space between date and time, the session
	// time zone for tstzrange), which a decoder of the binary bounds would
	// have to reproduce for every subtype. A custom range type is unknown to
	// pgx and text already.
	pgtype.Int4rangeOID, pgtype.Int4rangeArrayOID,
	pgtype.Int8rangeOID, pgtype.Int8rangeArrayOID,
	pgtype.NumrangeOID, pgtype.NumrangeArrayOID,
	pgtype.DaterangeOID, pgtype.DaterangeArrayOID,
	pgtype.TsrangeOID, pgtype.TsrangeArrayOID,
	pgtype.TstzrangeOID, pgtype.TstzrangeArrayOID,
	// The builtin multiranges, one JSON string each like the ranges
	// (multirange_out's braces around range_out's text of each range, '{}'
	// for the empty one). pgx's multirange codec follows the range codec it
	// captured when its default map was built, so the range entries above do
	// not reach them. pgx registers no codec for their arrays, text already;
	// listed so that a pgx that does keeps them in text.
	pgtype.Int4multirangeOID, pgtype.Int4multirangeArrayOID,
	pgtype.Int8multirangeOID, pgtype.Int8multirangeArrayOID,
	pgtype.NummultirangeOID, pgtype.NummultirangeArrayOID,
	pgtype.DatemultirangeOID, pgtype.DatemultirangeArrayOID,
	pgtype.TsmultirangeOID, pgtype.TsmultirangeArrayOID,
	pgtype.TstzmultirangeOID, pgtype.TstzmultirangeArrayOID,
}

// isoDateStyle returns the DateStyle to ask the server for: ISO output, plus
// the field order (MDY, DMY, YMD) of a DateStyle already in the connection
// parameters (from the URL), whatever the case of its key. The other keys
// spelling it are dropped, so one value reaches the server.
func isoDateStyle(params map[string]string) string {
	order, implied := "", ""
	for key, value := range params {
		if !strings.EqualFold(key, "datestyle") {
			continue
		}
		for _, part := range strings.Split(value, ",") {
			switch p := strings.ToUpper(strings.TrimSpace(part)); p {
			case "MDY", "DMY", "YMD":
				order = p
			case "EURO", "EUROPEAN":
				order = "DMY"
			case "US", "NONEURO", "NONEUROPEAN":
				order = "MDY"
			case "GERMAN": // implies day first, unless an order is given
				implied = "DMY"
			}
		}
		delete(params, key)
	}
	if order == "" {
		order = implied
	}
	if order == "" {
		return "ISO"
	}
	return "ISO, " + order
}

// searchPathSet is the set_config that gives a connection
// Database.SchemaSearchPath, "" when none is configured. It is a session
// setting set with SQL, not a startup parameter, which a pooler such as
// PgBouncer refuses by default; so a RESET does not restore it, and the
// release of an autocommit connection runs this instead (see roleSettings).
func searchPathSet() string {
	if len(dbe.config.SchemaSearchPath) == 0 {
		return ""
	}
	// an escape-string literal, read the same whatever
	// standard_conforming_strings says: a backslash or an apostrophe in a
	// quoted schema name is escaped
	path := strings.Join(dbe.config.SchemaSearchPath, ", ")
	path = strings.NewReplacer(`\`, `\\`, "'", "''").Replace(path)
	return "set_config('search_path', E'" + path + "', false)"
}

type Database struct {
	DatabaseInfo
	activation    chan struct{}
	activationErr error
	pool          *pgxpool.Pool
	// info is the schema cache. It is read by every request goroutine and
	// replaced wholesale on reload, so it is held in an atomic pointer: readers
	// call info.Load(), the reloader calls info.Store(). Never copy Database by
	// value (the atomic makes that unsafe).
	info atomic.Pointer[SchemaInfo]
	// statements says how the connections of the pool prepare the statements
	// of a batch (see statementsInBatch)
	statements int
	// connect caches CanConnect per role until the next schema cache reload
	connect sync.Map
}

// connectQuery answers whether a role has CONNECT on a database, directly or
// through the roles it inherits from. No row means that the role does not
// exist: the role switch of the request reports that.
const connectQuery = `SELECT has_database_privilege(r.oid, d.oid, 'CONNECT')
	FROM pg_catalog.pg_roles r, pg_catalog.pg_database d
	WHERE r.rolname = $1 AND d.datname = $2`

// CanConnect reports whether role has the CONNECT privilege on db. SmoothDB
// connects as the authenticator and then switches role, so PostgreSQL checks
// CONNECT only for the authenticator; this is the check for the request role.
// The answer is cached per role until the next schema cache reload.
func (db *Database) CanConnect(ctx context.Context, role string) (bool, error) {
	if v, ok := db.connect.Load(role); ok {
		return v.(bool), nil
	}
	conn, err := acquireBounded(ctx, dbe.mainDb)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	allowed := true
	err = conn.QueryRow(ctx, connectQuery, role, db.Name).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		allowed, err = true, nil
	}
	if err != nil {
		return false, err
	}
	db.connect.Store(role, allowed)
	return allowed, nil
}

// activate initializes a database and starts its connection pool
func (db *Database) activate(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			db.activationErr = err
		}
		close(db.activation)
	}()

	connString := dbe.config.URL
	config, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return err
	}
	config.ConnConfig.Config.Database = db.Name
	config.MinConns = dbe.config.MinPoolConnections
	config.MaxConns = dbe.config.MaxPoolConnections
	if idle := time.Duration(dbe.config.PoolMaxIdleTime) * time.Second; idle > 0 {
		config.MaxConnIdleTime = idle
		// pgxpool closes idle connections only on its health check (one
		// minute by default): a longer period would keep a connection open
		// well past the idle time.
		if config.HealthCheckPeriod > idle {
			config.HealthCheckPeriod = idle
		}
	}
	if lifetime := time.Duration(dbe.config.PoolMaxLifetime) * time.Second; lifetime > 0 {
		config.MaxConnLifetime = lifetime
	}
	config.ConnConfig.Tracer = dbe.dbtracer
	db.statements = statementsInBatch(config.ConnConfig)
	// The text form of a timestamp or a date (a field of a composite that
	// arrives in text) is converted to what to_json prints on the assumption
	// that it is ISO, the output style pgx assumes as well: pin it at startup
	// (only the output style: the order part, MDY/DMY, that reads ambiguous
	// input, keeps the server's setting).
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams["DateStyle"] = isoDateStyle(config.ConnConfig.RuntimeParams)
	// built here: AfterConnect runs on the pool's goroutines, also after the
	// engine that created the pool is replaced (a library or a test that
	// starts another), so it reads nothing of the engine
	searchPath := searchPathSet()
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		conn.PgConn().CustomData()[loginUserKey] = conn.PgConn().ParameterStatus("session_authorization")
		// Force text format for the types the serializers do not decode in
		// binary (pgx v5.9+ defaults to binary for them). Registered before
		// the composites below, so that a composite with such a field is
		// requested in text too (its codec supports binary only when every
		// field does).
		for _, oid := range textFormatOnlyTypes {
			dt, ok := conn.TypeMap().TypeForOID(oid)
			if !ok {
				continue
			}
			conn.TypeMap().RegisterType(&pgtype.Type{
				Name:  dt.Name,
				OID:   oid,
				Codec: &pgtype.TextFormatOnlyCodec{Codec: dt.Codec},
			})
		}
		if searchPath != "" {
			if _, err := conn.Exec(ctx, "SELECT "+searchPath); err != nil {
				return err
			}
		}
		info := db.info.Load()
		if info == nil {
			return nil
		}
		for _, t := range info.cachedComposites {
			var fields []pgtype.CompositeCodecField
			known := true
			for _, oid := range t.SubTypeIds {
				dt, ok := conn.TypeMap().TypeForOID(oid)
				if !ok {
					known = false
					break
				}
				fields = append(fields, pgtype.CompositeCodecField{Name: dt.Name, Type: dt})
			}
			if !known {
				// A field of a type pgx does not know (a custom range, a
				// domain, a composite not registered yet): left unregistered,
				// the composite is requested in text, which the serializers
				// parse at any nesting. Registered without the field, it
				// would be requested in binary and carry that field in a
				// format the serializers cannot decode.
				continue
			}
			conn.TypeMap().RegisterType(&pgtype.Type{Name: t.Name, OID: t.Id, Codec: &pgtype.CompositeCodec{Fields: fields}})
		}
		return nil
	}

	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	c := ContextWithDbConn(context.Background(), db, conn)
	info, err := NewSchemaInfo(c, db)
	if err != nil {
		return err
	}
	db.info.Store(info)

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return err
	}
	db.pool = pool

	return nil
}

func (db *Database) Close() {
	db.pool.Close()
}

// @@ to be implemented and used
func (db *Database) refreshTable(ctx context.Context, name string) {
	// table := Table{}
	// table.Columns, _ = db.GetColumns(ctx, name)
	// table.Struct = fieldsToStruct(table.Columns)
	// db.cachedTables[name] = table
}

// ReloadSchemaCache reloads the schema cache without restarting the server
func (db *Database) ReloadSchemaCache(ctx context.Context) error {
	conn, err := db.AcquireConnection(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire connection: %w", err)
	}
	defer conn.Release()

	// Create a context with the database connection
	c := ContextWithDbConn(ctx, db, conn.Conn())
	
	// Reload the schema info
	newInfo, err := NewSchemaInfo(c, db)
	if err != nil {
		return fmt.Errorf("failed to reload schema info: %w", err)
	}

	// Atomically replace the old schema info with the new one
	db.info.Store(newInfo)
	// a GRANT or REVOKE CONNECT takes effect with the reload
	db.connect.Clear()

	// The DDL that motivates a reload also invalidates the plans the
	// pool's connections keep for their cached statements: a view
	// recreated with other columns, or a column added to a table read with
	// RETURNING *, makes Postgres answer the next execution on each of them
	// with 0A000 "cached plan must not change result type". Drop the
	// connections along with the old schema info (what PostgREST does on a
	// schema cache reload): the idle ones close now, the ones in use when
	// released, and the pool stays open.
	db.pool.Reset()
	return nil
}

// AcquireConnection takes a connection from the pool. Unless the acquire is a
// request's (see the package's AcquireConnection), a connection used since
// its last cleanup is cleaned first: a function may have left its role or
// claims on the session, and an internal user (the schema reload, the
// activation of a database, a library caller) would run as them. Every lease
// counts as a use, a library caller's too: it may prepare the connection for
// a role and call such a function as well.
func (db *Database) AcquireConnection(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	data := conn.Conn().PgConn().CustomData()
	if ctx.Value(requestAcquireKey{}) == nil && data[requestUsedKey] != nil {
		if err := cleanSession(ctx, conn.Conn()); err != nil {
			conn.Release()
			return nil, err
		}
	}
	data[requestUsedKey] = true
	return conn, nil
}
