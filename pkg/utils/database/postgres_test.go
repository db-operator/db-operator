/*
 * Copyright 2021 kloeckner.i GmbH
 * Copyright 2026 DB-Operator Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package database

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/db-operator/db-operator/v2/pkg/test"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const createTestTable = `CREATE TABLE %s (role_id serial PRIMARY KEY, role_name VARCHAR (255) UNIQUE NOT NULL);`

func getPostgresAdmin() *DatabaseUser {
	return &DatabaseUser{
		Username: test.GetPostgresAdminUsername(),
		Password: test.GetPostgresAdminPassword(),
	}
}

func uniqueName() string {
	return "test_" + strings.ToLower(rand.Text()[:10])
}

// newPostgres returns a config with a unique database and main user, neither of which exists yet.
func newPostgres() (*Postgres, *DatabaseUser) {
	mainUser := &DatabaseUser{
		Username:   uniqueName(),
		Password:   "testpassword",
		AccessType: ACCESS_TYPE_MAINUSER,
		// Without this grant "Azure" test won't pass
		// Since the default user is admin anyway, this grant
		// doesn't change anything
		GrantToAdmin: true,
	}

	return &Postgres{
		Backend:  "local",
		Host:     test.GetPostgresHost(),
		Port:     test.GetPostgresPort(),
		Database: uniqueName(),
		MainUser: mainUser,
	}, mainUser
}

// setupDatabase creates the database and drops it when the test ends.
func setupDatabase(t *testing.T, p *Postgres) {
	t.Helper()
	require.NoError(t, p.createDatabase(t.Context(), getPostgresAdmin()))
	t.Cleanup(func() {
		database := *p
		database.ForceDelete = true
		// t.Context() is already canceled during cleanup
		assert.NoError(t, database.deleteDatabase(context.WithoutCancel(t.Context()), getPostgresAdmin()))
	})
}

// dropUserOnCleanup must be called after setupDatabase, so the user is dropped
// while the database holding its privileges still exists.
func dropUserOnCleanup(t *testing.T, p *Postgres, user *DatabaseUser) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		admin := getPostgresAdmin()
		if !p.isUserExist(ctx, admin, user) {
			return
		}
		if p.isDbExist(ctx, admin) {
			dropOwned := "DROP OWNED BY " + pq.QuoteIdentifier(user.Username)
			assert.NoError(t, p.executeExec(ctx, p.Database, dropOwned, admin))
		}
		assert.NoError(t, p.deleteUser(ctx, admin, user))
	})
}

func setupUser(t *testing.T, p *Postgres, user *DatabaseUser) {
	t.Helper()
	dropUserOnCleanup(t, p, user)
	require.NoError(t, p.createUser(t.Context(), getPostgresAdmin(), user))
}

// setupPostgres creates a database with its schemas and main user.
func setupPostgres(t *testing.T, schemas ...string) (*Postgres, *DatabaseUser) {
	t.Helper()
	p, mainUser := newPostgres()
	p.Schemas = schemas
	setupDatabase(t, p)
	require.NoError(t, p.createSchemas(t.Context(), getPostgresAdmin()))
	setupUser(t, p, mainUser)
	return p, mainUser
}

// requireAllowed is assertAllowed for queries that the rest of the test depends on.
func requireAllowed(t *testing.T, p *Postgres, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		require.NoError(t, p.execAsUser(t.Context(), query, user), query)
	}
}

func assertAllowed(t *testing.T, p *Postgres, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		assert.NoError(t, p.execAsUser(t.Context(), query, user), query)
	}
}

func assertDenied(t *testing.T, p *Postgres, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		assert.Error(t, p.execAsUser(t.Context(), query, user), query)
	}
}

func TestPostgresExecuteQuery(t *testing.T) {
	p, _ := newPostgres()
	assert.NoError(t, p.executeExec(t.Context(), "postgres", "SELECT 1;", getPostgresAdmin()))
}

func TestPostgresCreateDatabase(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("is idempotent", func(t *testing.T) {
		p, _ := newPostgres()
		setupDatabase(t, p)
		assert.NoError(t, p.createDatabase(t.Context(), admin))
	})

	t.Run("quotes the name", func(t *testing.T) {
		p, _ := newPostgres()
		p.Database = uniqueName() + `" quoted`
		setupDatabase(t, p)
		assert.True(t, p.isDbExist(t.Context(), admin))
	})

	t.Run("copies the template", func(t *testing.T) {
		template, _ := newPostgres()
		setupDatabase(t, template)
		require.NoError(t, template.executeExec(t.Context(), template.Database, "CREATE TABLE from_template (id integer)", admin))

		p, _ := newPostgres()
		p.Template = template.Database
		setupDatabase(t, p)

		assert.NoError(t, p.executeExec(t.Context(), p.Database, "SELECT id FROM from_template", admin))
		assert.Error(t, p.executeExec(t.Context(), p.Database, "SELECT unknown FROM from_template", admin))
	})
}

func TestPostgresDeleteDatabase(t *testing.T) {
	admin := getPostgresAdmin()
	p, _ := newPostgres()
	require.NoError(t, p.createDatabase(t.Context(), admin))

	require.NoError(t, p.deleteDatabase(t.Context(), admin))
	assert.False(t, p.isDbExist(t.Context(), admin))
	assert.NoError(t, p.deleteDatabase(t.Context(), admin), "deleting twice")
}

func TestPostgresDeleteDatabaseWithActiveConnection(t *testing.T) {
	admin := getPostgresAdmin()

	// keepConnectionBusy returns once the user has a running query in the database
	keepConnectionBusy := func(t *testing.T, p *Postgres, user *DatabaseUser) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			// Fails once the query is canceled or the database is dropped
			_ = p.execAsUser(context.WithoutCancel(t.Context()), "SELECT pg_sleep(30)", user)
		}()

		running := "SELECT 1 FROM pg_stat_activity WHERE query = 'SELECT pg_sleep(30)' AND datname = " + pq.QuoteLiteral(p.Database)
		require.Eventually(t, func() bool {
			return p.isRowExist(t.Context(), "postgres", running, admin.Username, admin.Password)
		}, 10*time.Second, 100*time.Millisecond)

		t.Cleanup(func() {
			// Canceling instead of terminating, so the driver doesn't rerun the query
			cancel := "SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE datname = " + pq.QuoteLiteral(p.Database)
			assert.NoError(t, p.executeExec(context.WithoutCancel(t.Context()), "postgres", cancel, admin))
			<-done
		})
	}

	t.Run("fails without force", func(t *testing.T) {
		p, user := setupPostgres(t)
		keepConnectionBusy(t, p, user)

		assert.ErrorContains(t, p.deleteDatabase(t.Context(), admin), "is being accessed by other users")
	})

	t.Run("succeeds with force", func(t *testing.T) {
		p, user := setupPostgres(t)
		p.ForceDelete = true
		keepConnectionBusy(t, p, user)

		assert.NoError(t, p.deleteDatabase(t.Context(), admin))
	})
}

func TestPostgresCreateOrUpdateUser(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("is idempotent", func(t *testing.T) {
		p, user := newPostgres()
		setupDatabase(t, p)
		dropUserOnCleanup(t, p, user)

		require.NoError(t, p.createOrUpdateUser(t.Context(), admin, user))
		assert.NoError(t, p.createOrUpdateUser(t.Context(), admin, user))
	})

	t.Run("does not run SQL from the user name", func(t *testing.T) {
		p, user := newPostgres()
		canary := uniqueName()
		user.Username = uniqueName() + `"; CREATE ROLE "` + canary + `" LOGIN; --`
		setupDatabase(t, p)
		dropUserOnCleanup(t, p, user)

		assert.NoError(t, p.createOrUpdateUser(t.Context(), admin, user))
		assert.False(t, p.isUserExist(t.Context(), admin, &DatabaseUser{Username: canary}),
			"injected statement executed: canary role exists")
	})
}

func TestPostgresDeleteUser(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("removes a user without privileges", func(t *testing.T) {
		p, user := setupPostgres(t)
		require.NoError(t, p.deleteDatabase(t.Context(), admin))

		require.NoError(t, p.deleteUser(t.Context(), admin, user))
		assert.False(t, p.isUserExist(t.Context(), admin, user))
	})

	t.Run("silently keeps a user with privileges", func(t *testing.T) {
		p, user := setupPostgres(t)

		assert.NoError(t, p.deleteUser(t.Context(), admin, user))
		assert.True(t, p.isUserExist(t.Context(), admin, user))
	})
}

func TestPostgresHandlerLifecycle(t *testing.T) {
	admin := getPostgresAdmin()
	p, user := newPostgres()

	require.NoError(t, CreateDatabase(t.Context(), p, admin))
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		assert.NoError(t, DeleteDatabase(ctx, p, admin))
		assert.NoError(t, DeleteUser(ctx, p, user, admin))
	})

	require.NoError(t, CreateOrUpdateUser(t.Context(), p, user, admin))
	assertAllowed(t, p, user, "SELECT 1")
}

func TestPostgresConnectionValuesAreQuoted(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("database name cannot override the host", func(t *testing.T) {
		p, _ := newPostgres()
		err := p.executeExec(t.Context(), "nope host=127.0.0.2", "SELECT 1", admin)
		assert.ErrorContains(t, err, `database "nope host=127.0.0.2" does not exist`)
	})

	passwords := map[string]string{
		"space":        "with space",
		"single quote": "with'quote",
		"backslash":    `with\backslash`,
		"parameter":    "x host=127.0.0.2",
	}
	for name, password := range passwords {
		t.Run("password with "+name, func(t *testing.T) {
			p, user := newPostgres()
			user.Password = password
			setupDatabase(t, p)
			setupUser(t, p, user)

			assertAllowed(t, p, user, "SELECT 1")
		})
	}

	t.Run("user and database name with spaces and quotes", func(t *testing.T) {
		p, user := newPostgres()
		p.Database = uniqueName() + ` it's \ here`
		user.Username = uniqueName() + ` it's \ me`
		setupDatabase(t, p)
		setupUser(t, p, user)

		assertAllowed(t, p, user, "SELECT 1")
	})
}

func TestPostgresQueryAsUser(t *testing.T) {
	p, user := setupPostgres(t)
	requireAllowed(t, p, user,
		"CREATE TABLE test (id integer PRIMARY KEY, name text)",
		"INSERT INTO test VALUES (1, 'test')",
	)

	res, err := p.QueryAsUser(t.Context(), "SELECT name FROM test", user)
	require.NoError(t, err)
	assert.Equal(t, "test", res)

	_, err = p.QueryAsUser(t.Context(), "SELECT * FROM test", user)
	assert.Error(t, err, "a row with several columns can't be scanned into a string")
}

func TestPostgresMainUserLifecycle(t *testing.T) {
	p, user := setupPostgres(t, "permtest")

	for _, schema := range []string{"permtest", "public"} {
		t.Run(schema, func(t *testing.T) {
			table := schema + ".test_1"
			requireAllowed(t, p, user, fmt.Sprintf(createTestTable, table))
			assertAllowed(t, p, user,
				"INSERT INTO "+table+" VALUES (1, 'test-1')",
				"SELECT * FROM "+table,
				"UPDATE "+table+" SET role_name = 'test-1-new' WHERE role_id = 1",
				"DELETE FROM "+table+" WHERE role_id = 1",
				"DROP TABLE "+table,
			)
		})
	}
}

func TestPostgresRestrictedUserLifecycle(t *testing.T) {
	admin := getPostgresAdmin()

	accessTypes := map[string]struct {
		accessType string
		canWrite   bool
	}{
		"readonly":  {accessType: ACCESS_TYPE_READONLY, canWrite: false},
		"readwrite": {accessType: ACCESS_TYPE_READWRITE, canWrite: true},
	}
	mainUserGrants := map[string]bool{
		"with admin grant":    true,
		"without admin grant": false,
	}

	for accessName, access := range accessTypes {
		for grantName, grantToAdmin := range mainUserGrants {
			t.Run(accessName+" "+grantName, func(t *testing.T) {
				p, mainUser := newPostgres()
				mainUser.GrantToAdmin = grantToAdmin
				p.Schemas = []string{"permtest"}
				setupDatabase(t, p)
				require.NoError(t, p.createSchemas(t.Context(), admin))
				setupUser(t, p, mainUser)

				// Objects created before and after the user, to cover current and default privileges
				requireAllowed(t, p, mainUser,
					"CREATE SEQUENCE permtest.test START 1",
					fmt.Sprintf(createTestTable, "permtest.test_1"),
				)
				user := &DatabaseUser{
					Username:     uniqueName(),
					Password:     "123123",
					AccessType:   access.accessType,
					GrantToAdmin: true,
				}
				setupUser(t, p, user)
				assert.Error(t, p.createUser(t.Context(), admin, user), "creating twice")
				assert.NoError(t, p.updateUser(t.Context(), admin, user))

				assertDenied(t, p, user, fmt.Sprintf(createTestTable, "permtest.test_2"))
				requireAllowed(t, p, mainUser, fmt.Sprintf(createTestTable, "permtest.test_2"))

				assertWrite := assertDenied
				if access.canWrite {
					assertWrite = assertAllowed
				}

				for _, table := range []string{"permtest.test_1", "permtest.test_2"} {
					requireAllowed(t, p, mainUser, "INSERT INTO "+table+" VALUES (1, 'test-1')")
					assertAllowed(t, p, user, "SELECT * FROM "+table)
					assertWrite(t, p, user,
						"INSERT INTO "+table+" VALUES (2, 'test-2')",
						"UPDATE "+table+" SET role_name = 'test-1-new' WHERE role_id = 1",
						"DELETE FROM "+table+" WHERE role_id = 2",
						"TRUNCATE TABLE "+table,
					)
					assertDenied(t, p, user, "DROP TABLE "+table)
				}

				assertAllowed(t, p, user, "SELECT nextval('permtest.test')")
				assertWrite(t, p, user, "SELECT setval('permtest.test', 10)")

				assert.NoError(t, p.revokePermissions(t.Context(), admin, user))
				assert.NoError(t, p.deleteUser(t.Context(), admin, user))
			})
		}
	}
}

func TestPostgresReadOnlyUserLifecycleRDSIAMImpersonateWorkaround(t *testing.T) {
	admin := getPostgresAdmin()
	p, mainUser := newPostgres()
	mainUser.GrantToAdmin = false
	p.Schemas = []string{"permtest"}
	p.RDSIAMImpersonateWorkaround = true
	setupDatabase(t, p)
	require.NoError(t, p.createSchemas(t.Context(), admin))
	setupUser(t, p, mainUser)

	user := &DatabaseUser{
		Username:     uniqueName(),
		Password:     "123123",
		AccessType:   ACCESS_TYPE_READONLY,
		GrantToAdmin: true,
	}
	setupUser(t, p, user)
	assert.NoError(t, p.updateUser(t.Context(), admin, user))

	// Default privileges from the workaround must apply to new objects.
	insert := "INSERT INTO permtest.test_1 VALUES (1, 'test-1')"
	requireAllowed(t, p, mainUser, fmt.Sprintf(createTestTable, "permtest.test_1"), insert)
	assertAllowed(t, p, user, "SELECT * FROM permtest.test_1")
	assertDenied(t, p, user, insert)

	assert.NoError(t, p.revokePermissions(t.Context(), admin, user))
	assert.NoError(t, p.deleteUser(t.Context(), admin, user))
}

func TestPostgresExecSettingRoleKeepsRoleOnSameConnection(t *testing.T) {
	admin := getPostgresAdmin()
	p, role := newPostgres()
	setupDatabase(t, p)
	setupUser(t, p, role)

	// Fails if the second statement lands on a new connection without the role.
	query := fmt.Sprintf(`DO $$ BEGIN IF current_user <> '%s' THEN RAISE EXCEPTION 'role not set on second statement, current_user=%%', current_user; END IF; END $$;`, role.Username)
	assert.NoError(t, p.execSettingRole(t.Context(), p.Database, query, role, admin))
}

func TestPostgresPublicSchema(t *testing.T) {
	cases := map[string]struct {
		monitoring   bool
		drop         bool
		expectExists bool
	}{
		"kept":                         {drop: false, expectExists: true},
		"dropped":                      {drop: true, expectExists: false},
		"kept because of monitoring":   {drop: true, monitoring: true, expectExists: true},
		"kept with monitoring enabled": {drop: false, monitoring: true, expectExists: true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, user := setupPostgres(t)
			p.Monitoring = tc.monitoring
			if tc.drop {
				// Errors are ignored, the schema check below shows the outcome
				_ = p.dropPublicSchema(t.Context(), getPostgresAdmin())
			}

			// With DropPublicSchema set, checkSchemas fails if the schema is still there
			p.DropPublicSchema = true
			err := p.checkSchemas(t.Context(), user)
			if tc.expectExists {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestPostgresSchemas(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("none requested", func(t *testing.T) {
		p, user := setupPostgres(t)
		require.NoError(t, p.createSchemas(t.Context(), admin))
		assert.NoError(t, p.checkSchemas(t.Context(), user))
	})

	t.Run("created on request", func(t *testing.T) {
		p, user := setupPostgres(t)
		p.Schemas = []string{"schema_1", "schema_2", "schema-3"}

		assert.Error(t, p.checkSchemas(t.Context(), user))
		require.NoError(t, p.createSchemas(t.Context(), admin))
		assert.NoError(t, p.checkSchemas(t.Context(), user))
	})
}

func TestPostgresExtensions(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("none requested", func(t *testing.T) {
		p, user := setupPostgres(t)
		require.NoError(t, p.addExtensions(t.Context(), admin))
		assert.NoError(t, p.checkExtensions(t.Context(), user))
	})

	t.Run("added on request", func(t *testing.T) {
		p, user := setupPostgres(t)
		p.Extensions = []string{"pgcrypto", "uuid-ossp"}

		assert.Error(t, p.checkExtensions(t.Context(), user))
		require.NoError(t, p.addExtensions(t.Context(), admin))
		assert.NoError(t, p.checkExtensions(t.Context(), user))
	})

	t.Run("added by monitoring", func(t *testing.T) {
		p, user := setupPostgres(t)
		p.Monitoring = true
		require.NoError(t, p.enableMonitoring(t.Context(), admin))

		p.Extensions = []string{"pg_stat_statements"}
		assert.NoError(t, p.checkExtensions(t.Context(), user))
	})
}

func TestPostgresGetServerVersion(t *testing.T) {
	p, _ := newPostgres()
	setupDatabase(t, p)
	got, err := p.GetServerVersion(t.Context(), getPostgresAdmin())
	require.NoError(t, err)
	assert.NotEmpty(t, got)
}

func TestPostgresGetCredentials(t *testing.T) {
	p, user := newPostgres()

	assert.Equal(t, Credentials{
		Name:     p.Database,
		Username: user.Username,
		Password: user.Password,
	}, p.GetCredentials(t.Context(), user))
}

func TestPostgresParseAdminCredentials(t *testing.T) {
	cases := map[string]struct {
		data     map[string][]byte
		expected *DatabaseUser
	}{
		"unknown key": {
			data: map[string][]byte{"unknownkey": []byte("wrong")},
		},
		"user and password": {
			data:     map[string][]byte{"user": []byte("admin"), "password": []byte("secret")},
			expected: &DatabaseUser{Username: "admin", Password: "secret"},
		},
		"postgresql-password": {
			data:     map[string][]byte{"postgresql-password": []byte("passw0rd")},
			expected: &DatabaseUser{Username: "postgres", Password: "passw0rd"},
		},
		"postgresql-postgres-password": {
			data:     map[string][]byte{"postgresql-postgres-password": []byte("passw0rd")},
			expected: &DatabaseUser{Username: "postgres", Password: "passw0rd"},
		},
	}

	p, _ := newPostgres()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := p.ParseAdminCredentials(t.Context(), tc.data)
			if tc.expected == nil {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expected.Username, got.Username)
			assert.Equal(t, tc.expected.Password, got.Password)
		})
	}
}

// setupUnprivilegedRole creates a role that can log in but not manage anything.
// Call it before setupDatabase, so the database is gone when the role gets dropped.
func setupUnprivilegedRole(t *testing.T) *DatabaseUser {
	t.Helper()
	p, _ := newPostgres()
	admin := getPostgresAdmin()
	role := &DatabaseUser{Username: uniqueName(), Password: "123123"}

	create := fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD %s", pq.QuoteIdentifier(role.Username), pq.QuoteLiteral(role.Password))
	require.NoError(t, p.executeExec(t.Context(), "postgres", create, admin))
	t.Cleanup(func() {
		drop := "DROP ROLE " + pq.QuoteIdentifier(role.Username)
		assert.NoError(t, p.executeExec(context.WithoutCancel(t.Context()), "postgres", drop, admin))
	})
	return role
}

// assertForbidden checks that the call failed for lack of privileges and nothing else.
func assertForbidden(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	var pqErr *pq.Error
	if assert.ErrorAs(t, err, &pqErr, msgAndArgs...) {
		assert.Equal(t, "42501", string(pqErr.Code), pqErr.Message)
	}
}

func TestPostgresSSLMode(t *testing.T) {
	cases := map[string]struct {
		enabled    bool
		skipVerify bool
		expected   string
	}{
		"disabled":              {enabled: false, expected: "disable"},
		"disabled, skip verify": {enabled: false, skipVerify: true, expected: "disable"},
		"verified":              {enabled: true, expected: "verify-ca"},
		"unverified":            {enabled: true, skipVerify: true, expected: "require"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := Postgres{SSLEnabled: tc.enabled, SkipCAVerify: tc.skipVerify}
			assert.Equal(t, tc.expected, p.sslMode())
		})
	}
}

func TestPostgresGetDatabaseAddress(t *testing.T) {
	p, _ := newPostgres()
	assert.Equal(t, DatabaseAddress{Host: p.Host, Port: p.Port}, p.GetDatabaseAddress(t.Context()))
}

func TestPostgresUnreachableServer(t *testing.T) {
	p, user := newPostgres()
	p.Port = 1
	admin := getPostgresAdmin()
	ctx := t.Context()

	calls := map[string]func() error{
		"executeExec":     func() error { return p.executeExec(ctx, "postgres", "SELECT 1", admin) },
		"execAsUser":      func() error { return p.execAsUser(ctx, "SELECT 1", user) },
		"execSettingRole": func() error { return p.execSettingRole(ctx, "postgres", "SELECT 1", user, admin) },
		"CheckStatus":     func() error { return p.CheckStatus(ctx, user) },
		"createSchemas": func() error {
			withSchema := *p
			withSchema.Schemas = []string{"unreachable"}
			return withSchema.createSchemas(ctx, admin)
		},
		"dropPublicSchema": func() error {
			dropping := *p
			dropping.DropPublicSchema = true
			return dropping.dropPublicSchema(ctx, admin)
		},
		"createDatabase": func() error { return p.createDatabase(ctx, admin) },
		"createUser":     func() error { return p.createUser(ctx, admin, user) },
		"createOrUpdateUser": func() error {
			return p.createOrUpdateUser(ctx, admin, user)
		},
		"QueryAsUser": func() error {
			_, err := p.QueryAsUser(ctx, "SELECT 1", user)
			return err
		},
		"GetServerVersion": func() error {
			_, err := p.GetServerVersion(ctx, admin)
			return err
		},
		"ListDatabases": func() error {
			_, err := p.ListDatabases(ctx, admin)
			return err
		},
		"ListUsers": func() error {
			_, err := p.ListUsers(ctx, admin)
			return err
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, call())
		})
	}

	t.Run("nothing is reported as existing", func(t *testing.T) {
		assert.False(t, p.isDbExist(ctx, admin))
		assert.False(t, p.isUserExist(ctx, admin, user))
	})
}

func TestPostgresList(t *testing.T) {
	p, user := setupPostgres(t)

	databases, err := p.ListDatabases(t.Context(), getPostgresAdmin())
	assert.NoError(t, err)
	assert.Contains(t, databases, p.Database)

	users, err := p.ListUsers(t.Context(), getPostgresAdmin())
	assert.NoError(t, err)
	assert.Contains(t, users, user.Username)
}

func TestPostgresCheckStatus(t *testing.T) {
	p, user := setupPostgres(t)

	t.Run("healthy", func(t *testing.T) {
		assert.NoError(t, p.CheckStatus(t.Context(), user))
	})

	t.Run("wrong password", func(t *testing.T) {
		wrong := &DatabaseUser{Username: user.Username, Password: "wrong"}
		assert.ErrorContains(t, p.CheckStatus(t.Context(), wrong), "db conn test failed")
	})

	t.Run("missing schema", func(t *testing.T) {
		config := *p
		config.Schemas = []string{"missing"}
		assert.Error(t, config.CheckStatus(t.Context(), user))
	})

	t.Run("missing extension", func(t *testing.T) {
		config := *p
		config.Extensions = []string{"missing"}
		assert.Error(t, config.CheckStatus(t.Context(), user))
	})
}

func TestPostgresCreateDatabaseErrors(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("missing template", func(t *testing.T) {
		p, _ := newPostgres()
		p.Template = uniqueName()
		assert.Error(t, p.createDatabase(t.Context(), admin))
	})

	cases := map[string]struct {
		configure func(p *Postgres)
		expected  string
	}{
		"unknown extension": {
			configure: func(p *Postgres) { p.Extensions = []string{"missing"} },
			expected:  "can not add extension",
		},
		"reserved schema name": {
			configure: func(p *Postgres) { p.Schemas = []string{"pg_reserved"} },
			expected:  "reserved",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, _ := newPostgres()
			setupDatabase(t, p)

			config := *p
			tc.configure(&config)
			assert.ErrorContains(t, config.createDatabase(t.Context(), admin), tc.expected)
		})
	}

	unprivileged := map[string]struct {
		configure func(p *Postgres)
		expected  string
	}{
		"monitoring": {
			configure: func(p *Postgres) { p.Monitoring = true },
			expected:  "can not enable monitoring",
		},
		"dropping the public schema": {
			configure: func(p *Postgres) { p.DropPublicSchema = true },
			expected:  "can not drop public schema",
		},
	}
	for name, tc := range unprivileged {
		t.Run(name+" without privileges", func(t *testing.T) {
			role := setupUnprivilegedRole(t)
			p, _ := newPostgres()
			setupDatabase(t, p)

			config := *p
			tc.configure(&config)
			assert.ErrorContains(t, config.createDatabase(t.Context(), role), tc.expected)
		})
	}

	t.Run("public schema dropped without other schemas", func(t *testing.T) {
		p, _ := newPostgres()
		p.DropPublicSchema = true
		setupDatabase(t, p)
	})
}

func TestPostgresExecSettingRoleErrors(t *testing.T) {
	admin := getPostgresAdmin()
	p, role := setupPostgres(t)

	assert.Error(t, p.execSettingRole(t.Context(), p.Database, "SELECT 1", &DatabaseUser{Username: uniqueName()}, admin), "unknown role")
	assert.Error(t, p.execSettingRole(t.Context(), p.Database, "SELECT * FROM missing", role, admin), "failing query")
}

func TestPostgresExtraPrivileges(t *testing.T) {
	admin := getPostgresAdmin()

	t.Run("granted and revoked", func(t *testing.T) {
		p, _ := setupPostgres(t)
		user := &DatabaseUser{
			Username:             uniqueName(),
			Password:             "123123",
			AccessType:           ACCESS_TYPE_READONLY,
			ExtraPrivileges:      []string{"pg_monitor"},
			GrantToAdminOnDelete: true,
		}
		setupUser(t, p, user)

		isMember := fmt.Sprintf("SELECT 1 FROM pg_auth_members WHERE roleid = 'pg_monitor'::regrole AND member = %s::regrole", pq.QuoteLiteral(user.Username))
		assert.True(t, p.isRowExist(t.Context(), "postgres", isMember, admin.Username, admin.Password))

		require.NoError(t, p.revokePermissions(t.Context(), admin, user))
		assert.False(t, p.isRowExist(t.Context(), "postgres", isMember, admin.Username, admin.Password))
	})

	t.Run("unknown role", func(t *testing.T) {
		p, _ := setupPostgres(t)
		user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: ACCESS_TYPE_READONLY}
		setupUser(t, p, user)
		user.ExtraPrivileges = []string{uniqueName()}

		assert.Error(t, p.setUserPermission(t.Context(), admin, user))
		assert.Error(t, p.revokePermissions(t.Context(), admin, user))
	})
}

func TestPostgresPermissionErrors(t *testing.T) {
	admin := getPostgresAdmin()
	accessTypes := []string{ACCESS_TYPE_MAINUSER, ACCESS_TYPE_READONLY, ACCESS_TYPE_READWRITE}

	t.Run("unknown access type", func(t *testing.T) {
		p, _ := setupPostgres(t)
		user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: "unknown"}
		dropUserOnCleanup(t, p, user)

		assert.ErrorContains(t, p.createUser(t.Context(), admin, user), "unknown access type")
		assert.ErrorContains(t, p.createOrUpdateUser(t.Context(), admin, user), "unknown access type")
	})

	t.Run("missing schema", func(t *testing.T) {
		p, user := setupPostgres(t)
		p.Schemas = []string{"missing"}

		for _, accessType := range accessTypes {
			user.AccessType = accessType
			assert.Error(t, p.setUserPermission(t.Context(), admin, user), accessType)
		}
		user.AccessType = ACCESS_TYPE_READONLY
		assert.Error(t, p.revokePermissions(t.Context(), admin, user))
	})

	t.Run("managing users without privileges", func(t *testing.T) {
		role := setupUnprivilegedRole(t)
		p, user := setupPostgres(t)
		newUser := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: ACCESS_TYPE_READONLY}

		assertForbidden(t, p.createUser(t.Context(), role, newUser))
		assertForbidden(t, p.createOrUpdateUser(t.Context(), role, newUser))
		assertForbidden(t, p.createOrUpdateUser(t.Context(), role, user), "updating")
		assertForbidden(t, p.deleteUser(t.Context(), role, user))
		assert.Error(t, p.updateUser(t.Context(), admin, newUser), "updating a missing user")
	})

	// The first statement that fails depends on the objects that exist in the schema
	objects := map[string]string{
		"a table":    "CREATE TABLE existing (id integer)",
		"a sequence": "CREATE SEQUENCE existing",
		"no objects": "SELECT 1",
	}
	for object, create := range objects {
		for _, accessType := range []string{ACCESS_TYPE_READONLY, ACCESS_TYPE_READWRITE} {
			t.Run("granting "+accessType+" on "+object+" without privileges", func(t *testing.T) {
				role := setupUnprivilegedRole(t)
				p, mainUser := setupPostgres(t)
				user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: accessType}
				setupUser(t, p, user)
				requireAllowed(t, p, mainUser, create)

				assertForbidden(t, p.setUserPermission(t.Context(), role, user))
			})
		}
	}

	for _, accessType := range []string{ACCESS_TYPE_READONLY, ACCESS_TYPE_READWRITE} {
		t.Run("RDS workaround can't set the role for "+accessType, func(t *testing.T) {
			role := setupUnprivilegedRole(t)
			p, _ := setupPostgres(t)
			user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: accessType}
			setupUser(t, p, user)
			p.RDSIAMImpersonateWorkaround = true

			assertForbidden(t, p.setUserPermission(t.Context(), role, user))
		})
	}

	t.Run("revoking without privileges", func(t *testing.T) {
		role := setupUnprivilegedRole(t)
		p, _ := setupPostgres(t)
		user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: ACCESS_TYPE_READONLY}
		setupUser(t, p, user)

		assertForbidden(t, p.revokePermissions(t.Context(), role, user), "default privileges")

		// The role may alter its own default privileges, so dropping owned objects fails next
		p.MainUser = role
		assertForbidden(t, p.revokePermissions(t.Context(), role, user), "owned objects")
	})
}
