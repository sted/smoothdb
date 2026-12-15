package database

const DEFAULT_ANON = "anon"

type Config struct {
	URL                    string   `comment:"Database URL"`
	MinPoolConnections     int32    `comment:"Minimum connections per pool, which stay open while the server runs (default: 0)"`
	MaxPoolConnections     int32    `comment:"Maximum connections per pool, one pool for each database in use, as PostgREST's db-pool (default: 10)"`
	PoolMaxIdleTime        int      `comment:"Seconds after which a pool closes an idle connection above the minimum, as PostgREST's db-pool-max-idletime; 0 for the pgx default of 30 minutes (default: 30)"`
	PoolMaxLifetime        int      `comment:"Seconds after which a pool closes a connection, as PostgREST's db-pool-max-lifetime; 0 for the pgx default of 1 hour (default: 1800)"`
	AnonRole               string   `comment:"Anonymous role (default: '' for no anon)"`
	AllowedDatabases       []string `comment:"Allowed databases (default: [] for all)"`
	SchemaSearchPath       []string `comment:"Schema search path (default: [] for Postgres search path)"`
	ExposedSchemas         []string `comment:"Schemas a Profile header may select, the first is the default (default: [] for every schema except pg_* and information_schema, the first of the search path as default)"`
	TransactionMode        string   `comment:"General transaction mode for operations: none, commit, commit-allow-override, rollback, rollback-allow-override (default: none)"`
	AggregatesEnabled      bool     `comment:"Enable aggregate functions (default: true)"`
	PlanEnabled            bool     `comment:"Answer the EXPLAIN plan of a request with Accept: application/vnd.pgrst.plan, as PostgREST's db-plan-enabled (default: false)"`
	MaxRecursiveDepth      int      `comment:"Maximum recursive query depth; 0 disables recursive queries (default: 100)"`
	PoolAcquisitionTimeout int      `comment:"Seconds a request waits for a pool connection before answering 504, 0 to wait without a bound (default: 10)"`
	MaxRows                int64    `comment:"Maximum rows a read answers, at the top level and in each embed, as PostgREST's db-max-rows (default: 0 for no limit)"`
	ReadMarkerFunction     string   `comment:"Function that answers Prefer: read-marker on reads, with its schema, for example clock.read_marker of misc/read_marker.sql (default: '' for no read marker)"`
}

func DefaultConfig() *Config {
	return &Config{
		URL:                    "",
		MinPoolConnections:     0,
		MaxPoolConnections:     10,
		PoolMaxIdleTime:        30,
		PoolMaxLifetime:        1800,
		AnonRole:               "",
		TransactionMode:        "none",
		AggregatesEnabled:      true,
		MaxRecursiveDepth:      100,
		PoolAcquisitionTimeout: 10,
	}
}
