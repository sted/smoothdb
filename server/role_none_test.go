package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sted/smoothdb/test"
)

// The role claim is trusted, as in PostgREST 16.4 (Query/PreQuery.hs sets the
// role with set_config from the claim). Two values of it run the request as
// the authenticator: "none", which PostgreSQL reads as RESET ROLE, and the
// authenticator's own name. This test pins that parity. A refusal of "none"
// alone would not close the path, so the issuer must not let a user choose
// the claim, and the authenticator must hold no privilege of its own.
func TestRoleClaimCanNameTheAuthenticator(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, superuserURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	drop := []string{
		"DROP FUNCTION IF EXISTS rolenone_whoami()",
		"DROP ROLE IF EXISTS rolenone_authn",
		"DROP ROLE IF EXISTS rolenone_user",
		"DROP ROLE IF EXISTS rolenone_anon",
	}
	adminTxExec(t, conn, append(drop,
		"CREATE ROLE rolenone_authn LOGIN PASSWORD 'rolenone' NOINHERIT",
		"CREATE ROLE rolenone_user NOLOGIN",
		"CREATE ROLE rolenone_anon NOLOGIN",
		"GRANT rolenone_user, rolenone_anon TO rolenone_authn",
		"CREATE FUNCTION rolenone_whoami() RETURNS text LANGUAGE sql AS $$ SELECT current_user::text $$",
	)...)
	defer adminTxExec(t, conn, drop...)

	s := newPinnedTestServer(t, map[string]any{
		"Address":           "localhost:8361",
		"Database.URL":      "postgresql://rolenone_authn:rolenone@localhost:5432/postgres",
		"AllowAnon":         true,
		"Database.AnonRole": "rolenone_anon",
		"JWTSecret":         postgrestJWTSecret,
		"EnableAdminRoute":  false,
	})
	done := startTestServer(t, s)
	defer func() {
		s.Shutdown(context.Background())
		<-done
	}()
	base := "http://localhost:8361/api/postgres"
	cases := []struct{ description, role, runsAs string }{
		// control: the role switch works, a normal role runs as itself
		{"a normal role runs as itself", "rolenone_user", "rolenone_user"},
		{"the role none runs as the authenticator", "none", "rolenone_authn"},
		{"the authenticator's name runs as the authenticator", "rolenone_authn", "rolenone_authn"},
	}
	for _, c := range cases {
		token := signClaims(t, map[string]any{"role": c.role}, postgrestJWTSecret)
		test.Execute(t, bearer(base, token), []test.Test{
			{Description: c.description, Method: "POST", Query: "/rpc/rolenone_whoami", Body: `{}`,
				Expected: `"` + c.runsAs + `"`, Status: 200},
		})
	}
}
