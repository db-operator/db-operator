/*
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
	"testing"

	"github.com/db-operator/db-operator/v2/pkg/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getClickhouseAdmin() *DatabaseUser {
	return &DatabaseUser{
		Username: test.GetClickhouseAdminUser(),
		Password: test.GetClickhouseAdminPassword(),
	}
}

// newClickhouse returns a config with a unique database and main user, neither of which exists yet.
func newClickhouse() (*Clickhouse, *DatabaseUser) {
	mainUser := &DatabaseUser{Username: uniqueName(), Password: "testpassword", AccessType: ACCESS_TYPE_MAINUSER}
	return &Clickhouse{
		Host:     test.GetClickhouseHost(),
		Port:     test.GetClickhousePort(),
		Database: uniqueName(),
		Cluster:  test.GetClickhouseCluster(),
	}, mainUser
}

func setupClickhouseDatabase(t *testing.T, c *Clickhouse) {
	t.Helper()
	require.NoError(t, c.createDatabase(t.Context(), getClickhouseAdmin()))
	database := *c
	t.Cleanup(func() {
		// t.Context() is already canceled during cleanup
		assert.NoError(t, database.deleteDatabase(context.WithoutCancel(t.Context()), getClickhouseAdmin()))
	})
}

func dropClickhouseUserOnCleanup(t *testing.T, c *Clickhouse, user *DatabaseUser) {
	t.Helper()
	t.Cleanup(func() {
		assert.NoError(t, c.deleteUser(context.WithoutCancel(t.Context()), getClickhouseAdmin(), user))
	})
}

func setupClickhouseUser(t *testing.T, c *Clickhouse, user *DatabaseUser) {
	t.Helper()
	dropClickhouseUserOnCleanup(t, c, user)
	require.NoError(t, c.createUser(t.Context(), getClickhouseAdmin(), user))
}

// setupClickhouse creates a database with its main user.
func setupClickhouse(t *testing.T) (*Clickhouse, *DatabaseUser) {
	t.Helper()
	c, mainUser := newClickhouse()
	setupClickhouseDatabase(t, c)
	setupClickhouseUser(t, c, mainUser)
	return c, mainUser
}

// setupClickhouseTable creates a database holding a table with one row.
func setupClickhouseTable(t *testing.T) (*Clickhouse, *DatabaseUser, string) {
	t.Helper()
	c, mainUser := setupClickhouse(t)
	table := c.Database + ".test"
	assertClickhouseAllowed(t, c, mainUser,
		"CREATE TABLE "+table+" (id UInt32, name String) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO "+table+" VALUES (1, 'test')",
	)
	return c, mainUser, table
}

func setupClickhouseRole(t *testing.T, c *Clickhouse) string {
	t.Helper()
	admin := getClickhouseAdmin()
	role := uniqueName()
	require.NoError(t, c.executeQuery(t.Context(), "CREATE ROLE "+role+c.onCluster(), admin))
	t.Cleanup(func() {
		assert.NoError(t, c.executeQuery(context.WithoutCancel(t.Context()), "DROP ROLE "+role+c.onCluster(), admin))
	})
	return role
}

func assertClickhouseAllowed(t *testing.T, c *Clickhouse, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		assert.NoError(t, c.execAsUser(t.Context(), query, user), query)
	}
}

func assertClickhouseDenied(t *testing.T, c *Clickhouse, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		assert.Error(t, c.execAsUser(t.Context(), query, user), query)
	}
}

func clickhouseDatabaseEngine(t *testing.T, c *Clickhouse) string {
	t.Helper()
	admin := getClickhouseAdmin()
	query := "SELECT ifNull((SELECT engine FROM system.databases WHERE name = " + clickhouseQuoteString(c.Database) + "), '')"
	engine, err := c.QueryAsUser(t.Context(), query, admin)
	require.NoError(t, err)
	return engine
}

func TestClickhouseExecuteQuery(t *testing.T) {
	c, _ := newClickhouse()
	admin := getClickhouseAdmin()

	assert.NoError(t, c.executeQuery(t.Context(), "SELECT 1", admin))
	assert.Error(t, c.executeQuery(t.Context(), "SELECT * FROM missing.missing", admin))

	admin.Password = "wrongpass"
	assert.Error(t, c.executeQuery(t.Context(), "SELECT 1", admin))
}

func TestClickhouseCreateAndDeleteDatabase(t *testing.T) {
	admin := getClickhouseAdmin()

	for name, testCase := range map[string]struct{ suffix, cluster, engine string }{
		"without cluster": {engine: "Atomic"},
		"on cluster":      {cluster: test.GetClickhouseCluster(), engine: "Replicated"},
		"backtick":        {suffix: "` quoted", cluster: test.GetClickhouseCluster(), engine: "Replicated"},
		"single quote":    {suffix: "' quoted", cluster: test.GetClickhouseCluster(), engine: "Replicated"},
		"backslash":       {suffix: `\ quoted`, cluster: test.GetClickhouseCluster(), engine: "Replicated"},
	} {
		t.Run(name, func(t *testing.T) {
			if name != "without cluster" && testCase.cluster == "" {
				t.Skip("CLICKHOUSE_CLUSTER is not set")
			}
			c, user := newClickhouse()
			c.Database += testCase.suffix
			c.Cluster = testCase.cluster

			require.NoError(t, c.createDatabase(t.Context(), admin))
			assert.NoError(t, c.createDatabase(t.Context(), admin), "creating twice")
			assert.Equal(t, testCase.engine, clickhouseDatabaseEngine(t, c))
			setupClickhouseUser(t, c, user)
			assert.NoError(t, c.CheckStatus(t.Context(), user))

			require.NoError(t, c.deleteDatabase(t.Context(), admin))
			assert.Error(t, c.CheckStatus(t.Context(), user))
			assert.Empty(t, clickhouseDatabaseEngine(t, c))
			assert.NoError(t, c.deleteDatabase(t.Context(), admin), "deleting twice")
		})
	}
}

func TestClickhouseCreateOrUpdateUser(t *testing.T) {
	admin := getClickhouseAdmin()

	t.Run("creates and then changes the password", func(t *testing.T) {
		c, user := newClickhouse()
		setupClickhouseDatabase(t, c)
		dropClickhouseUserOnCleanup(t, c, user)

		require.NoError(t, c.createOrUpdateUser(t.Context(), admin, user))
		old := *user
		user.Password = "changed"
		require.NoError(t, c.createOrUpdateUser(t.Context(), admin, user))

		assert.NoError(t, c.CheckStatus(t.Context(), user))
		assert.Error(t, c.CheckStatus(t.Context(), &old))
	})

	t.Run("refuses to create twice or update a missing user", func(t *testing.T) {
		c, user := setupClickhouse(t)
		assert.ErrorContains(t, c.createUser(t.Context(), admin, user), "already exists")

		missing := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: ACCESS_TYPE_READONLY}
		assert.ErrorContains(t, c.updateUser(t.Context(), admin, missing), "doesn't exist")
	})

	t.Run("unknown access type", func(t *testing.T) {
		c, user := newClickhouse()
		user.AccessType = "unknown"
		dropClickhouseUserOnCleanup(t, c, user)

		assert.ErrorContains(t, c.createUser(t.Context(), admin, user), "unknown access type")
		assert.ErrorContains(t, c.createOrUpdateUser(t.Context(), admin, user), "unknown access type")
	})

	t.Run("errors don't contain the password", func(t *testing.T) {
		c, weak := setupClickhouse(t)
		weak.AccessType = ACCESS_TYPE_READONLY
		user := &DatabaseUser{Username: uniqueName(), Password: "very-secret", AccessType: ACCESS_TYPE_READONLY}
		unknownCluster := *c
		unknownCluster.Cluster = "unknown"

		for _, err := range []error{
			c.createUser(t.Context(), weak, user),
			unknownCluster.createUser(t.Context(), admin, user),
		} {
			require.Error(t, err)
			assert.NotContains(t, err.Error(), user.Password)
		}
	})
}

func TestClickhousePermissions(t *testing.T) {
	admin := getClickhouseAdmin()

	t.Run("main user", func(t *testing.T) {
		c, user, table := setupClickhouseTable(t)

		assertClickhouseAllowed(t, c, user,
			"ALTER TABLE "+table+" UPDATE name = 'new' WHERE id = 1",
			"ALTER TABLE "+table+" DELETE WHERE id = 1",
			"ALTER TABLE "+table+" ADD COLUMN extra String",
			"DROP TABLE "+table+" SYNC",
		)
		assertClickhouseDenied(t, c, user, "CREATE DATABASE "+uniqueName(), "CREATE USER "+uniqueName())
	})

	for accessType, canWrite := range map[string]bool{
		ACCESS_TYPE_READONLY:  false,
		ACCESS_TYPE_READWRITE: true,
	} {
		t.Run(accessType, func(t *testing.T) {
			c, mainUser, table := setupClickhouseTable(t)
			user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: accessType}
			setupClickhouseUser(t, c, user)

			// Tables created after the user was, are covered as well
			later := c.Database + ".later"
			assertClickhouseAllowed(t, c, mainUser, "CREATE TABLE "+later+" (id UInt32) ENGINE = MergeTree ORDER BY id")
			assertClickhouseAllowed(t, c, user, "SELECT * FROM "+table, "SELECT * FROM "+later)
			assertClickhouseDenied(t, c, user,
				"CREATE TABLE "+c.Database+".other (id UInt32) ENGINE = MergeTree ORDER BY id",
				"DROP TABLE "+table,
			)

			check := assertClickhouseDenied
			if canWrite {
				check = assertClickhouseAllowed
			}
			check(t, c, user,
				"INSERT INTO "+table+" VALUES (2, 'test')",
				"ALTER TABLE "+table+" UPDATE name = 'new' WHERE id = 1",
				"ALTER TABLE "+table+" DELETE WHERE id = 1",
			)
		})
	}

	t.Run("main user can't reach other databases", func(t *testing.T) {
		c, user := setupClickhouse(t)
		_, _, secret := setupClickhouseTable(t)
		own := c.Database

		assertClickhouseDenied(t, c, user,
			"SELECT * FROM "+secret,
			"CREATE VIEW "+own+".v DEFINER = "+admin.Username+" SQL SECURITY DEFINER AS SELECT * FROM "+secret,
			"CREATE VIEW "+own+".v SQL SECURITY NONE AS SELECT * FROM "+secret,
			"CREATE MATERIALIZED VIEW "+own+".mv ENGINE = MergeTree ORDER BY id POPULATE AS SELECT * FROM "+secret,
		)
	})

	t.Run("a wildcard in the database name matches nothing else", func(t *testing.T) {
		other, _, secret := setupClickhouseTable(t)
		c, user := newClickhouse()
		c.Database = other.Database[:len(other.Database)-1] + "*"
		setupClickhouseDatabase(t, c)
		setupClickhouseUser(t, c, user)

		assertClickhouseDenied(t, c, user, "SELECT * FROM "+secret)
	})

	t.Run("revoked", func(t *testing.T) {
		c, user := setupClickhouse(t)

		require.NoError(t, c.revokePermissions(t.Context(), admin, user))
		assert.Error(t, c.CheckStatus(t.Context(), user))
	})

	t.Run("revoking from a missing user", func(t *testing.T) {
		c, user := newClickhouse()
		assert.NoError(t, c.revokePermissions(t.Context(), admin, user))
	})

	t.Run("extra privileges", func(t *testing.T) {
		shared, _, table := setupClickhouseTable(t)
		c, user := newClickhouse()
		role := setupClickhouseRole(t, c)
		require.NoError(t, c.executeQuery(t.Context(), "GRANT"+c.onCluster()+" SELECT ON "+shared.Database+".* TO "+role, admin))
		setupClickhouseDatabase(t, c)
		user.ExtraPrivileges = []string{role}
		setupClickhouseUser(t, c, user)

		assertClickhouseAllowed(t, c, user, "SELECT * FROM "+table)
		require.NoError(t, c.revokePermissions(t.Context(), admin, user))
		assertClickhouseDenied(t, c, user, "SELECT * FROM "+table)
	})

	t.Run("unknown extra privilege", func(t *testing.T) {
		c, user := setupClickhouse(t)
		user.ExtraPrivileges = []string{uniqueName()}

		assert.Error(t, c.setUserPermission(t.Context(), admin, user))
		assert.Error(t, c.revokePermissions(t.Context(), admin, user))
	})
}

func TestClickhouseDeleteUser(t *testing.T) {
	admin := getClickhouseAdmin()
	c, user := setupClickhouse(t)

	require.NoError(t, c.deleteUser(t.Context(), admin, user))
	assert.False(t, c.isUserExist(t.Context(), admin, user))
	assert.NoError(t, c.deleteUser(t.Context(), admin, user), "deleting twice")
}

func TestClickhousePasswordsAreQuoted(t *testing.T) {
	for name, password := range map[string]string{
		"space":          "with space",
		"single quote":   "with'quote",
		"backslash":      `with\backslash`,
		"trailing slash": `trailing\`,
		"comment":        "known' -- ",
		"question mark":  "what?",
	} {
		t.Run(name, func(t *testing.T) {
			c, user := newClickhouse()
			user.Password = password
			setupClickhouseDatabase(t, c)
			setupClickhouseUser(t, c, user)
			assert.NoError(t, c.CheckStatus(t.Context(), user))

			require.NoError(t, c.updateUser(t.Context(), getClickhouseAdmin(), user))
			assert.NoError(t, c.CheckStatus(t.Context(), user))

			truncated := *user
			truncated.Password = "known"
			assert.Error(t, c.CheckStatus(t.Context(), &truncated))
		})
	}
}

// Each payload extends a single statement, the server doesn't accept stacked ones.
func TestClickhouseDoesNotRunInjectedSQL(t *testing.T) {
	admin := getClickhouseAdmin()

	t.Run("user name can't grant access to another user", func(t *testing.T) {
		c, user := setupClickhouse(t)
		_, bystander := setupClickhouse(t)
		malicious := *user
		malicious.Username += "`, `" + bystander.Username

		_ = c.setUserPermission(t.Context(), admin, &malicious)
		assert.Error(t, c.CheckStatus(t.Context(), bystander))
	})

	t.Run("database name can't grant access to another user", func(t *testing.T) {
		c, user := setupClickhouse(t)
		_, bystander := setupClickhouse(t)
		malicious := *c
		malicious.Database += "`.* TO `" + bystander.Username + "` -- "

		_ = malicious.setUserPermission(t.Context(), admin, user)
		assert.Error(t, c.CheckStatus(t.Context(), bystander))
	})

	t.Run("extra privilege can't grant a role to another user", func(t *testing.T) {
		c, user := setupClickhouse(t)
		_, bystander := setupClickhouse(t)
		role := setupClickhouseRole(t, c)
		require.NoError(t, c.executeQuery(t.Context(), "GRANT"+c.onCluster()+" SELECT ON "+c.Database+".* TO "+role, admin))
		user.ExtraPrivileges = []string{role + "` TO `" + bystander.Username + "` -- "}

		assert.Error(t, c.setUserPermission(t.Context(), admin, user))
		assert.Error(t, c.CheckStatus(t.Context(), bystander), "injected grant was executed")
	})
}

func TestClickhouseHandlerLifecycle(t *testing.T) {
	admin := getClickhouseAdmin()
	c, user := newClickhouse()

	require.NoError(t, CreateDatabase(t.Context(), c, admin))
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		assert.NoError(t, DeleteDatabase(ctx, c, admin))
		assert.NoError(t, DeleteUser(ctx, c, user, admin))
	})

	require.NoError(t, CreateOrUpdateUser(t.Context(), c, user, admin))
	assert.NoError(t, c.CheckStatus(t.Context(), user))
}

func TestClickhouseQueryAsUser(t *testing.T) {
	c, user, table := setupClickhouseTable(t)

	res, err := c.QueryAsUser(t.Context(), "SELECT name FROM "+table, user)
	require.NoError(t, err)
	assert.Equal(t, "test", res)

	_, err = c.QueryAsUser(t.Context(), "SELECT * FROM "+table, user)
	assert.Error(t, err, "a row with several columns can't be scanned into a string")
}

func TestClickhouseList(t *testing.T) {
	c, user := setupClickhouse(t)

	databases, err := c.ListDatabases(t.Context(), getClickhouseAdmin())
	require.NoError(t, err)
	assert.Contains(t, databases, c.Database)

	users, err := c.ListUsers(t.Context(), getClickhouseAdmin())
	require.NoError(t, err)
	assert.Contains(t, users, user.Username)
}

func TestClickhouseUnreachableServer(t *testing.T) {
	c, user := newClickhouse()
	c.Port = 1
	c.SSLEnabled = true
	admin := getClickhouseAdmin()

	assert.Error(t, c.createDatabase(t.Context(), admin))
	assert.Error(t, c.createOrUpdateUser(t.Context(), admin, user))
	assert.False(t, c.isUserExist(t.Context(), admin, user))
	assert.Error(t, c.CheckStatus(t.Context(), user))
	_, err := c.QueryAsUser(t.Context(), "SELECT 1", user)
	assert.Error(t, err)
	_, err = c.GetServerVersion(t.Context(), admin)
	assert.Error(t, err)
	_, err = c.ListUsers(t.Context(), admin)
	assert.Error(t, err)
}

func TestClickhouseGetServerVersion(t *testing.T) {
	c, _ := newClickhouse()

	version, err := c.GetServerVersion(t.Context(), getClickhouseAdmin())
	require.NoError(t, err)
	assert.NotEmpty(t, version)
}

func TestClickhouseGetCredentials(t *testing.T) {
	c, user := newClickhouse()

	assert.Equal(t, Credentials{Name: c.Database, Username: user.Username, Password: user.Password},
		c.GetCredentials(t.Context(), user))
	assert.Equal(t, DatabaseAddress{Host: c.Host, Port: c.Port}, c.GetDatabaseAddress(t.Context()))
}

func TestClickhouseParseAdminCredentials(t *testing.T) {
	c, _ := newClickhouse()

	for name, testCase := range map[string]struct {
		data     map[string][]byte
		expected *DatabaseUser
	}{
		"user and password": {
			data:     map[string][]byte{"user": []byte("admin"), "password": []byte("secret")},
			expected: &DatabaseUser{Username: "admin", Password: "secret"},
		},
		"default user": {
			data:     map[string][]byte{"password": []byte("secret")},
			expected: &DatabaseUser{Username: "default", Password: "secret"},
		},
		"no password": {data: map[string][]byte{"unknown": []byte("wrong")}},
	} {
		t.Run(name, func(t *testing.T) {
			admin, err := c.ParseAdminCredentials(t.Context(), testCase.data)
			if testCase.expected == nil {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, testCase.expected, admin)
		})
	}
}

func TestClickhouseQuoting(t *testing.T) {
	assert.Equal(t, "`ns-db`", clickhouseQuoteIdent("ns-db"))
	assert.Equal(t, "`a\\`b`", clickhouseQuoteIdent("a`b"))
	assert.Equal(t, "'it\\'s'", clickhouseQuoteString("it's"))
	assert.Equal(t, "'a\\\\b'", clickhouseQuoteString("a\\b"))
}
