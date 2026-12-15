package test_api

import (
	"log"
	"os"
	"testing"

	"github.com/sted/smoothdb/authn"
	"github.com/sted/smoothdb/server"
	"github.com/sted/smoothdb/test"
)

const testDatabaseURL = "postgresql://postgres:postgres@localhost:5432/postgres"

var (
	srv        *server.Server
	adminToken string
	user1Token string
	user2Token string
)

func TestMain(m *testing.M) {
	c := map[string]any{
		"Address":             "localhost:8082",
		"VerboseErrors":       true, // the suites assert hint/details in error bodies
		"AllowAnon":           false,
		"EnableAdminRoute":    true,
		"AdminRoles":          []string{"*"}, // the gate has its own test (server/admin_security_test.go)
		"LoginMode":           "db",
		"JWTSecret":           "smoothdb-test-suite-secret-0123456789",
		"LoginRateLimit":      5,
		"SessionMode":         "claims",
		"Database.URL":        testDatabaseURL,
		"JQ.Enabled":          true,
		"JQ.MaxOutputBytes":   65536,
		"Logging.Level":       "info",
		"Logging.FileLogging": true,
		"Logging.FilePath":    "../../smoothdb.log",
		"Logging.StdOut":      false,
		// the clock of the read marker tests (read_marker_test.go)
		"Database.ReadMarkerFunction": "clock.read_marker",
		// the CORS headers, also without a local config.jsonc
		"CORSAllowedOrigins": []string{"*"},
	}
	s, err := server.NewServerWithConfig(c,
		&server.ConfigOptions{
			ConfigFilePath: "../../config.jsonc",
			SkipFlags:      true,
		})
	if err != nil {
		log.Fatal(err)
	}
	srv = s

	go s.Start()
	if err := test.WaitForServer("http://localhost:8082"); err != nil {
		log.Fatal(err)
	}

	// Tear-up

	postgresToken, _ := authn.GenerateToken("postgres", s.JWTSecret())
	adminToken, _ = authn.GenerateToken("admin", s.JWTSecret())
	user1Token, _ = authn.GenerateToken("user1", s.JWTSecret())
	user2Token, _ = authn.GenerateToken("user2", s.JWTSecret())

	cmdConfig := test.Config{
		BaseUrl:       "http://localhost:8082/admin",
		CommonHeaders: test.Headers{"Authorization": {postgresToken}},
	}

	commands := []test.Command{
		// create role admin
		{
			Method: "POST",
			Query:  "/roles",
			Body: `{
				"name": "admin",
				"issuperuser": true,
				"cancreatedatabases": true
			}`,
		},
		// grant role admin to auth
		{
			Method: "POST",
			Query:  "/grants",
			Body: `{
				"targetname": "admin",
				"grantee": "auth"
			}`,
		},
		// create role user1
		{
			Method: "POST",
			Query:  "/users",
			Body: `{
				"name": "user1"
			}`,
		},
		// grant role user1 to auth
		{
			Method: "POST",
			Query:  "/grants",
			Body: `{
				"targetname": "user1",
				"grantee": "auth"
			}`,
		},
		// create role user2
		{
			Method: "POST",
			Query:  "/users",
			Body: `{
				"name": "user2"
			}`,
		},
		// grant role user2 to auth
		{
			Method: "POST",
			Query:  "/grants",
			Body: `{
				"targetname": "user2",
				"grantee": "auth"
			}`,
		},
		// delete database dbtest
		{
			Method:  "DELETE",
			Query:   "/databases/dbtest",
			Headers: test.Headers{"Authorization": {adminToken}},
		},
		// create database dbtest
		{
			Method:  "POST",
			Query:   "/databases",
			Body:    `{"name": "dbtest"}`,
			Headers: test.Headers{"Authorization": {adminToken}},
		},
	}
	test.Prepare(cmdConfig, commands)

	code := m.Run()

	// Tear-down

	os.Exit(code)
}
