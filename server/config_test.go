package server

import (
	"encoding/base64"
	"strings"
	"testing"
)

// testJWTSecret has the 32 characters that checkConfig requires of a passphrase
const testJWTSecret = "config-test-secret-0123456789abcdef"

// testDatabaseURL is the URL of a configuration that checkConfig accepts and
// then connects with. Without a URL, pgx connects as the OS user, which has no
// role in the PostgreSQL of a CI runner.
const testDatabaseURL = "postgresql://postgres:postgres@localhost:5432/postgres"

// An empty JWT secret with authentication enabled means tokens are signed/verified
// with an empty HMAC key — anyone can forge a token for any role. The server must
// refuse to start rather than only warn.
func TestCheckConfigRejectsEmptyJWTSecret(t *testing.T) {
	cfg := defaultConfig()
	cfg.LoginMode = "jwt"
	cfg.JWTSecret = ""

	err := checkConfig(cfg)
	if err == nil {
		t.Fatal("expected checkConfig to reject an empty JWTSecret with auth enabled")
	}
	if !strings.Contains(err.Error(), "JWTSecret") {
		t.Errorf("expected error to mention JWTSecret, got: %v", err)
	}
}

// LoginAllowTrust is off by default; debug mode, which sets LoginMode "db",
// turns it on, so a local trust server still signs in.
func TestLoginAllowTrustDefaults(t *testing.T) {
	t.Setenv("SMOOTHDB_DEBUG", "")
	cfg := defaultConfig()
	getEnvironment(cfg)
	if cfg.LoginAllowTrust {
		t.Error("LoginAllowTrust is on by default")
	}
	t.Setenv("SMOOTHDB_DEBUG", "true")
	cfg = defaultConfig()
	getEnvironment(cfg)
	if !cfg.LoginAllowTrust {
		t.Error("debug mode does not set LoginAllowTrust")
	}
}

// As PostgREST's db-schemas, Database.ExposedSchemas may not name pg_catalog or
// information_schema: the server does not start (Config.hs, parseDbSchemas).
func TestCheckConfigRejectsCatalogSchemas(t *testing.T) {
	for _, schema := range []string{"pg_catalog", "information_schema"} {
		cfg := defaultConfig()
		cfg.Database.ExposedSchemas = []string{"api", schema}
		err := checkConfig(cfg)
		if err == nil {
			t.Errorf("ExposedSchemas with %s: no error", schema)
		} else if !strings.Contains(err.Error(), "'"+schema+"'") {
			t.Errorf("ExposedSchemas with %s: %v", schema, err)
		}
	}
	cfg := defaultConfig()
	cfg.Database.URL = testDatabaseURL
	cfg.Database.ExposedSchemas = []string{"api", "pg_toast"}
	if err := checkConfig(cfg); err != nil {
		t.Errorf("ExposedSchemas with pg_toast: %v", err)
	}
}

// A passphrase JWTSecret must have at least 32 characters, as PostgREST
// requires (Config.hs, parseSecret): any issued token lets an attacker try
// the passphrases of an HS256 key offline. The length is the one of the
// decoded bytes when JWTSecretIsBase64 is set. A JWK or a JWK set is not a
// passphrase and has no minimum. Debug mode accepts a short passphrase.
func TestCheckConfigJWTSecretLength(t *testing.T) {
	short := strings.Repeat("s", 31)
	long := strings.Repeat("s", 32)
	cases := []struct {
		name   string
		set    func(*Config)
		refuse bool
	}{
		{"31 characters", func(c *Config) { c.JWTSecret = short }, true},
		{"32 characters", func(c *Config) { c.JWTSecret = long }, false},
		{"31 bytes in base64", func(c *Config) {
			c.JWTSecret = base64.StdEncoding.EncodeToString([]byte(short))
			c.JWTSecretIsBase64 = true
		}, true},
		{"32 bytes in base64", func(c *Config) {
			c.JWTSecret = base64.StdEncoding.EncodeToString([]byte(long))
			c.JWTSecretIsBase64 = true
		}, false},
		{"short oct JWK", func(c *Config) { c.JWTSecret = `{"kty":"oct","k":"c2VjcmV0"}` }, false},
		{"31 characters in debug mode", func(c *Config) { c.JWTSecret = short; c.debug = true }, false},
		{"31 characters, authentication off", func(c *Config) { c.JWTSecret = short; c.LoginMode = "none" }, true},
	}
	for _, c := range cases {
		cfg := defaultConfig()
		cfg.Database.URL = testDatabaseURL
		c.set(cfg)
		err := checkConfig(cfg)
		if c.refuse {
			if err == nil || !strings.Contains(err.Error(), "at least 32 characters") {
				t.Errorf("%s: expected the length error, got %v", c.name, err)
			}
		} else if err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
		}
	}
}

// SMOOTHDB_DEBUG sets the debug flag that admits a short passphrase.
func TestDebugModeAdmitsShortJWTSecret(t *testing.T) {
	t.Setenv("SMOOTHDB_DEBUG", "true")
	t.Setenv("SMOOTHDB_JWT_SECRET", "short")
	t.Setenv("SMOOTHDB_DATABASE_URL", testDatabaseURL)
	cfg := defaultConfig()
	getEnvironment(cfg)
	if err := checkConfig(cfg); err != nil {
		t.Errorf("debug mode with a short secret: %v", err)
	}
}

// Debug mode is a dev convenience and should not require the operator to set a
// secret by hand — but it must not fall back to the empty (forgeable) key. It
// should auto-generate a strong random secret.
func TestDebugModeGeneratesJWTSecret(t *testing.T) {
	t.Setenv("SMOOTHDB_DEBUG", "true")
	t.Setenv("SMOOTHDB_JWT_SECRET", "")

	cfg := defaultConfig()
	cfg.JWTSecret = ""
	getEnvironment(cfg)

	if cfg.JWTSecret == "" {
		t.Fatal("debug mode should auto-generate a JWTSecret instead of leaving it empty")
	}
	if len(cfg.JWTSecret) < 32 {
		t.Errorf("auto-generated secret too short (%d chars); want a strong random value", len(cfg.JWTSecret))
	}
}

// AdminRoles is empty by default, which refuses the admin routes to every
// role. Debug mode opens them to every role unless AdminRoles names some,
// and SMOOTHDB_ADMIN_ROLES sets the list.
func TestAdminRolesDefaults(t *testing.T) {
	t.Setenv("SMOOTHDB_DEBUG", "")
	t.Setenv("SMOOTHDB_ADMIN_ROLES", "")
	cfg := defaultConfig()
	getEnvironment(cfg)
	if len(cfg.AdminRoles) != 0 {
		t.Errorf("default AdminRoles %v, want empty", cfg.AdminRoles)
	}

	t.Setenv("SMOOTHDB_DEBUG", "true")
	cfg = defaultConfig()
	getEnvironment(cfg)
	if len(cfg.AdminRoles) != 1 || cfg.AdminRoles[0] != "*" {
		t.Errorf("debug AdminRoles %v, want [*]", cfg.AdminRoles)
	}
	cfg = defaultConfig()
	cfg.AdminRoles = []string{"collhub"}
	getEnvironment(cfg)
	if len(cfg.AdminRoles) != 1 || cfg.AdminRoles[0] != "collhub" {
		t.Errorf("debug with AdminRoles [collhub]: %v, want [collhub]", cfg.AdminRoles)
	}

	t.Setenv("SMOOTHDB_DEBUG", "")
	t.Setenv("SMOOTHDB_ADMIN_ROLES", "collhub,service_role")
	cfg = defaultConfig()
	getEnvironment(cfg)
	if len(cfg.AdminRoles) != 2 || cfg.AdminRoles[0] != "collhub" || cfg.AdminRoles[1] != "service_role" {
		t.Errorf("SMOOTHDB_ADMIN_ROLES: %v, want [collhub service_role]", cfg.AdminRoles)
	}
}

// Verbose database errors (hint, detail) are a fingerprinting aid for an
// attacker. The safe default is off; development opts in.
func TestVerboseErrorsDefaultsToFalse(t *testing.T) {
	if defaultConfig().VerboseErrors {
		t.Fatal("VerboseErrors must default to false")
	}
}

// ErrorVerbosity is normal, verbose or minimal. VerboseErrors true is an alias
// of verbose, and contradicts any other explicit value.
func TestCheckConfigErrorVerbosity(t *testing.T) {
	if got := defaultConfig().ErrorVerbosity; got != "normal" {
		t.Errorf("default ErrorVerbosity: got %q, want \"normal\"", got)
	}
	tests := []struct {
		verbosity string
		verbose   bool
		want      string // "" for a configuration error
	}{
		{"normal", false, "normal"},
		{"verbose", false, "verbose"},
		{"minimal", false, "minimal"},
		{"normal", true, "verbose"},
		{"verbose", true, "verbose"},
		{"minimal", true, ""},
		{"bogus", false, ""},
	}
	for _, tt := range tests {
		cfg := defaultConfig()
		cfg.Database.URL = testDatabaseURL
		cfg.ErrorVerbosity = tt.verbosity
		cfg.VerboseErrors = tt.verbose
		err := checkConfig(cfg)
		if tt.want == "" {
			if err == nil || !strings.Contains(err.Error(), "ErrorVerbosity") {
				t.Errorf("%s, VerboseErrors %v: want an ErrorVerbosity error, got %v", tt.verbosity, tt.verbose, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s, VerboseErrors %v: %v", tt.verbosity, tt.verbose, err)
		} else if cfg.ErrorVerbosity != tt.want {
			t.Errorf("%s, VerboseErrors %v: got %q, want %q", tt.verbosity, tt.verbose, cfg.ErrorVerbosity, tt.want)
		}
	}
}

// SessionMode selects how much a session caches: nothing ("none"), the verified
// claims and the prepared connection ("role"), or the claims only ("claims").
// Anything else is a configuration error, caught before the JWT secret check.
func TestCheckConfigValidatesSessionMode(t *testing.T) {
	cfg := defaultConfig()
	cfg.LoginMode = "jwt"
	cfg.JWTSecret = ""
	cfg.SessionMode = "bogus"
	err := checkConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "SessionMode") {
		t.Fatalf("expected a SessionMode error, got %v", err)
	}
	cfg.SessionMode = "claims"
	err = checkConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "JWTSecret") {
		t.Fatalf("\"claims\" must pass the mode check and reach the secret check, got %v", err)
	}
}

// The default SessionMode caches the verified claims and keeps no
// connection: "role", which kept the prepared connection on the session, is a
// deprecated alias of it.
func TestSessionModeDefaultsToClaims(t *testing.T) {
	if got := defaultConfig().SessionMode; got != "claims" {
		t.Errorf("default SessionMode: got %q, want \"claims\"", got)
	}
}

// The JWT settings of PostgREST (jwt-role-claim-key, jwt-aud,
// jwt-secret-is-base64) are checked at startup, as PostgREST refuses to start
// on an invalid value, before the database check.
func TestCheckConfigRejectsInvalidJWTSettings(t *testing.T) {
	cases := []struct {
		name, key string
		set       func(*Config)
	}{
		{"role claim key", "JWTRoleClaimKey", func(c *Config) { c.JWTRoleClaimKey = "role.other" }},
		{"audience", "JWTAud", func(c *Config) { c.JWTAud = "http://x y" }},
		{"base64 secret", "JWTSecret", func(c *Config) { c.JWTSecret = "!!!notbase64!!!"; c.JWTSecretIsBase64 = true }},
	}
	for _, c := range cases {
		cfg := defaultConfig()
		cfg.JWTSecret = testJWTSecret
		c.set(cfg)
		err := checkConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), c.key) {
			t.Errorf("%s: expected an error naming %s, got %v", c.name, c.key, err)
		}
	}
}

// The new JWT settings come from the environment like SMOOTHDB_JWT_SECRET.
func TestJWTSettingsFromEnvironment(t *testing.T) {
	t.Setenv("SMOOTHDB_JWT_ROLE_CLAIM_KEY", "$.app.role")
	t.Setenv("SMOOTHDB_JWT_AUD", "youraudience")
	t.Setenv("SMOOTHDB_JWT_SECRET_IS_BASE64", "true")
	cfg := defaultConfig()
	if cfg.JWTRoleClaimKey != "$.role" || cfg.JWTAud != "" || cfg.JWTSecretIsBase64 {
		t.Fatalf("defaults: %q %q %v", cfg.JWTRoleClaimKey, cfg.JWTAud, cfg.JWTSecretIsBase64)
	}
	getEnvironment(cfg)
	if cfg.JWTRoleClaimKey != "$.app.role" || cfg.JWTAud != "youraudience" || !cfg.JWTSecretIsBase64 {
		t.Errorf("from the environment: %q %q %v", cfg.JWTRoleClaimKey, cfg.JWTAud, cfg.JWTSecretIsBase64)
	}
}

// JWTKeys is read from SMOOTHDB_JWT_KEYS and checked at startup; a JWTSecret
// that is a JWK(S) must hold the key /token signs with when LoginMode is "db".
func TestJWTKeysConfig(t *testing.T) {
	t.Setenv("SMOOTHDB_JWT_KEYS", `[{"kty":"oct","k":"c2VjcmV0","kid":"legacy"}]`)
	cfg := defaultConfig()
	getEnvironment(cfg)
	if cfg.JWTKeys != `[{"kty":"oct","k":"c2VjcmV0","kid":"legacy"}]` {
		t.Fatalf("JWTKeys from the environment: %q", cfg.JWTKeys)
	}

	cfg = defaultConfig()
	cfg.JWTSecret = testJWTSecret
	cfg.JWTKeys = `[{"kty":"oct","k":"c2VjcmV0"}]` // no kid
	if err := checkConfig(cfg); err == nil || !strings.Contains(err.Error(), "JWTKeys") {
		t.Errorf("an invalid JWTKeys must stop the server, got %v", err)
	}

	cfg = defaultConfig()
	cfg.LoginMode = "db"
	cfg.JWTSecret = `{"kty":"EC","crv":"P-256","x":"dQkl4PP7doIatL26VhEwCWO-DLZpO5lgOJRv0DV7lwI","y":"6O9vSWaLewDQmn_aKz99BV8uHM4ksFy7BL9AbsmoPJ0"}`
	if err := checkConfig(cfg); err == nil || !strings.Contains(err.Error(), "JWTSecret") {
		t.Errorf("LoginMode db needs an HMAC key to sign with, got %v", err)
	}
}

// Database.MaxRows (PostgREST's db-max-rows) is off by default and can be
// set from the environment, like the database URL.
func TestMaxRowsFromEnvironment(t *testing.T) {
	if defaultConfig().Database.MaxRows != 0 {
		t.Fatal("Database.MaxRows must default to 0, no limit")
	}
	t.Setenv("SMOOTHDB_DATABASE_MAX_ROWS", "1000")
	cfg := defaultConfig()
	getEnvironment(cfg)
	if cfg.Database.MaxRows != 1000 {
		t.Errorf("SMOOTHDB_DATABASE_MAX_ROWS: want 1000, got %d", cfg.Database.MaxRows)
	}
}

// The tokens of /token (LoginMode "db") carry the role in a top-level "role"
// claim: a JWTRoleClaimKey that looks elsewhere could not read the role of the
// tokens the server itself issues, so that combination stops the server. The
// default key, in both its spellings, is accepted.
func TestCheckConfigLoginModeDBNeedsTopLevelRole(t *testing.T) {
	for _, key := range []string{"$.app.role", "$.roles[0]", ".app.role"} {
		cfg := defaultConfig()
		cfg.LoginMode = "db"
		cfg.JWTSecret = testJWTSecret
		cfg.JWTRoleClaimKey = key
		err := checkConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "JWTRoleClaimKey") || !strings.Contains(err.Error(), "LoginMode") {
			t.Errorf("%q: expected an error naming JWTRoleClaimKey and LoginMode, got %v", key, err)
		}
	}
	for _, key := range []string{"$.role", ".role", ""} {
		cfg := defaultConfig()
		cfg.LoginMode = "db"
		cfg.JWTSecret = testJWTSecret
		cfg.JWTRoleClaimKey = key
		// the check before the database one: an unreachable database fails
		// past it
		cfg.Database.URL = "postgresql://nobody@localhost:1/none"
		if err := checkConfig(cfg); err == nil || strings.Contains(err.Error(), "JWTRoleClaimKey") {
			t.Errorf("%q: expected the database error only, got %v", key, err)
		}
	}
	// a custom key is fine when /token is off
	cfg := defaultConfig()
	cfg.LoginMode = "gotrue"
	cfg.JWTSecret = testJWTSecret
	cfg.JWTRoleClaimKey = "$.app.role"
	cfg.Database.URL = "postgresql://nobody@localhost:1/none"
	if err := checkConfig(cfg); err == nil || strings.Contains(err.Error(), "JWTRoleClaimKey") {
		t.Errorf("gotrue with a custom key: expected the database error only, got %v", err)
	}
}
