/*
 * Copyright 2021 kloeckner.i GmbH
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
	"strings"
	"testing"

	"github.com/db-operator/db-operator/v2/pkg/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getMysqlAdmin() *DatabaseUser {
	return &DatabaseUser{Username: "root", Password: test.GetMysqlAdminPassword()}
}

// newMysql returns a config with a unique database and main user, neither of which exists yet.
func newMysql() (*Mysql, *DatabaseUser) {
	mainUser := &DatabaseUser{Username: uniqueName(), Password: "testpassword", AccessType: ACCESS_TYPE_MAINUSER}
	return &Mysql{
		Backend:  "local",
		Host:     test.GetMysqlHost(),
		Port:     test.GetMysqlPort(),
		Database: uniqueName(),
	}, mainUser
}

func setupMysqlDatabase(t *testing.T, m *Mysql) {
	t.Helper()
	require.NoError(t, m.createDatabase(t.Context(), getMysqlAdmin()))
	database := *m
	t.Cleanup(func() {
		// t.Context() is already canceled during cleanup
		assert.NoError(t, database.deleteDatabase(context.WithoutCancel(t.Context()), getMysqlAdmin()))
	})
}

func dropMysqlUserOnCleanup(t *testing.T, m *Mysql, user *DatabaseUser) {
	t.Helper()
	t.Cleanup(func() {
		assert.NoError(t, m.deleteUser(context.WithoutCancel(t.Context()), getMysqlAdmin(), user))
	})
}

func setupMysqlUser(t *testing.T, m *Mysql, user *DatabaseUser) {
	t.Helper()
	dropMysqlUserOnCleanup(t, m, user)
	require.NoError(t, m.createUser(t.Context(), getMysqlAdmin(), user))
}

// setupMysql creates a database with its main user.
func setupMysql(t *testing.T) (*Mysql, *DatabaseUser) {
	t.Helper()
	m, mainUser := newMysql()
	setupMysqlDatabase(t, m)
	setupMysqlUser(t, m, mainUser)
	return m, mainUser
}

// setupBystander creates a user that has no access to anything.
func setupBystander(t *testing.T, m *Mysql) *DatabaseUser {
	t.Helper()
	other, _ := newMysql()
	setupMysqlDatabase(t, other)
	bystander := &DatabaseUser{Username: uniqueName(), Password: "testpassword", AccessType: ACCESS_TYPE_READONLY}
	setupMysqlUser(t, other, bystander)
	return bystander
}

func setupMysqlRole(t *testing.T, m *Mysql) string {
	t.Helper()
	role := uniqueName()
	require.NoError(t, m.executeQuery(t.Context(), "CREATE ROLE "+role, getMysqlAdmin()))
	t.Cleanup(func() {
		assert.NoError(t, m.executeQuery(context.WithoutCancel(t.Context()), "DROP ROLE "+role, getMysqlAdmin()))
	})
	return role
}

func hasRole(t *testing.T, m *Mysql, user *DatabaseUser, role string) bool {
	t.Helper()
	query := "SELECT 1 FROM mysql.roles_mapping WHERE User = '" + user.Username + "' AND Role = '" + role + "'"
	return m.isRowExist(t.Context(), query, getMysqlAdmin())
}

// appendSQLMode changes the mode of all new connections until the test ends.
func appendSQLMode(t *testing.T, m *Mysql, mode string) {
	t.Helper()
	admin := getMysqlAdmin()
	db, err := m.getDbConn(t.Context(), admin.Username, admin.Password)
	require.NoError(t, err)
	defer db.Close()

	var previous string
	require.NoError(t, db.QueryRow("SELECT @@GLOBAL.sql_mode").Scan(&previous))
	_, err = db.Exec("SET GLOBAL sql_mode = ?", previous+","+mode)
	require.NoError(t, err)

	t.Cleanup(func() {
		restore := "SET GLOBAL sql_mode = '" + previous + "'"
		assert.NoError(t, m.executeQuery(context.WithoutCancel(t.Context()), restore, admin))
	})
}

func assertMysqlAllowed(t *testing.T, m *Mysql, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		assert.NoError(t, m.execAsUser(t.Context(), query, user), query)
	}
}

func assertMysqlDenied(t *testing.T, m *Mysql, user *DatabaseUser, queries ...string) {
	t.Helper()
	for _, query := range queries {
		assert.Error(t, m.execAsUser(t.Context(), query, user), query)
	}
}

func TestMysqlExecuteQuery(t *testing.T) {
	m, _ := newMysql()
	admin := getMysqlAdmin()

	assert.NoError(t, m.executeQuery(t.Context(), "SELECT 1", admin))
	assert.Error(t, m.executeQuery(t.Context(), "SELECT * FROM missing.missing", admin))

	admin.Password = "wrongpass"
	assert.Error(t, m.executeQuery(t.Context(), "SELECT 1", admin))
}

func TestMysqlCreateAndDeleteDatabase(t *testing.T) {
	admin := getMysqlAdmin()

	for name, suffix := range map[string]string{
		"plain":        "",
		"backtick":     "` quoted",
		"single quote": "' quoted",
	} {
		t.Run(name, func(t *testing.T) {
			m, user := newMysql()
			m.Database += suffix
			require.NoError(t, m.createDatabase(t.Context(), admin))
			assert.NoError(t, m.createDatabase(t.Context(), admin), "creating twice")
			setupMysqlUser(t, m, user)
			assert.NoError(t, m.CheckStatus(t.Context(), user))

			require.NoError(t, m.deleteDatabase(t.Context(), admin))
			assert.Error(t, m.CheckStatus(t.Context(), user))
			assert.NoError(t, m.deleteDatabase(t.Context(), admin), "deleting twice")
		})
	}
}

func TestMysqlCheckStatus(t *testing.T) {
	m, user := setupMysql(t)
	assert.NoError(t, m.CheckStatus(t.Context(), user))

	wrongPassword := *user
	wrongPassword.Password = "wrongpass"
	assert.Error(t, m.CheckStatus(t.Context(), &wrongPassword))

	missing := *m
	missing.Database = uniqueName()
	assert.Error(t, missing.CheckStatus(t.Context(), user))

	google := *m
	google.Backend = "google"
	assert.Error(t, google.CheckStatus(t.Context(), user))
}

func TestMysqlCreateOrUpdateUser(t *testing.T) {
	admin := getMysqlAdmin()

	t.Run("creates and then changes the password", func(t *testing.T) {
		m, user := newMysql()
		setupMysqlDatabase(t, m)
		dropMysqlUserOnCleanup(t, m, user)

		require.NoError(t, m.createOrUpdateUser(t.Context(), admin, user))
		old := *user
		user.Password = "changed"
		require.NoError(t, m.createOrUpdateUser(t.Context(), admin, user))

		assertMysqlAllowed(t, m, user, "SELECT 1")
		assertMysqlDenied(t, m, &old, "SELECT 1")
	})

	t.Run("refuses to create twice or update a missing user", func(t *testing.T) {
		m, user := setupMysql(t)
		assert.ErrorContains(t, m.createUser(t.Context(), admin, user), "already exists")

		missing := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: ACCESS_TYPE_READONLY}
		assert.ErrorContains(t, m.updateUser(t.Context(), admin, missing), "doesn't exist")
	})

	t.Run("unknown access type", func(t *testing.T) {
		m, user := newMysql()
		user.AccessType = "unknown"
		dropMysqlUserOnCleanup(t, m, user)

		assert.ErrorContains(t, m.createUser(t.Context(), admin, user), "unknown access type")
		assert.ErrorContains(t, m.createOrUpdateUser(t.Context(), admin, user), "unknown access type")
	})
}

func TestMysqlPermissions(t *testing.T) {
	admin := getMysqlAdmin()

	for accessType, canWrite := range map[string]bool{
		ACCESS_TYPE_READONLY:  false,
		ACCESS_TYPE_READWRITE: true,
	} {
		t.Run(accessType, func(t *testing.T) {
			m, mainUser := setupMysql(t)
			user := &DatabaseUser{Username: uniqueName(), Password: "123123", AccessType: accessType}
			setupMysqlUser(t, m, user)

			// Tables created after the user was, are covered as well
			table := m.Database + ".test"
			assertMysqlAllowed(t, m, mainUser, "CREATE TABLE "+table+" (id int)")
			assertMysqlAllowed(t, m, user, "SELECT * FROM "+table)
			assertMysqlDenied(t, m, user, "CREATE TABLE "+m.Database+".other (id int)", "DROP TABLE "+table)

			check := assertMysqlDenied
			if canWrite {
				check = assertMysqlAllowed
			}
			check(t, m, user,
				"INSERT INTO "+table+" VALUES (1)",
				"UPDATE "+table+" SET id = 2",
				"DELETE FROM "+table,
			)
		})
	}

	t.Run("extra privileges", func(t *testing.T) {
		m, user := setupMysql(t)
		role := setupMysqlRole(t, m)
		user.ExtraPrivileges = []string{role}

		require.NoError(t, m.setUserPermission(t.Context(), admin, user))
		assert.True(t, hasRole(t, m, user, role))
		assert.NoError(t, m.revokePermissions(t.Context(), admin, user))
	})

	t.Run("unknown extra privilege", func(t *testing.T) {
		m, user := setupMysql(t)
		user.ExtraPrivileges = []string{uniqueName()}

		assert.Error(t, m.setUserPermission(t.Context(), admin, user))
	})

	t.Run("without grant privileges", func(t *testing.T) {
		m, user := setupMysql(t)
		unprivileged := setupBystander(t, m)

		for _, accessType := range []string{ACCESS_TYPE_MAINUSER, ACCESS_TYPE_READONLY, ACCESS_TYPE_READWRITE} {
			user.AccessType = accessType
			assert.Error(t, m.setUserPermission(t.Context(), unprivileged, user), accessType)
		}
		assert.Error(t, m.createDatabase(t.Context(), unprivileged))
	})
}

func TestMysqlDeleteUser(t *testing.T) {
	admin := getMysqlAdmin()
	m, user := setupMysql(t)

	require.NoError(t, m.deleteUser(t.Context(), admin, user))
	assert.False(t, m.isUserExist(t.Context(), admin, user))
	assert.NoError(t, m.deleteUser(t.Context(), admin, user), "deleting twice")
}

func TestMysqlPasswordsAreQuoted(t *testing.T) {
	passwords := map[string]string{
		"space":            "with space",
		"single quote":     "with'quote",
		"double quote":     `with"quote`,
		"backslash":        `with\backslash`,
		"trailing slash":   `trailing\`,
		"DSN delimiters":   "p@ss:w/rd?tls=false",
		"escaped SQL":      `\', canary #`,
		"statement ending": "'; --",
	}

	for _, mode := range []string{"default", "NO_BACKSLASH_ESCAPES"} {
		t.Run(mode, func(t *testing.T) {
			if mode != "default" {
				m, _ := newMysql()
				appendSQLMode(t, m, mode)
			}
			for name, password := range passwords {
				t.Run(name, func(t *testing.T) {
					m, user := newMysql()
					user.Password = password
					setupMysqlDatabase(t, m)
					setupMysqlUser(t, m, user)
					assertMysqlAllowed(t, m, user, "SELECT 1")

					require.NoError(t, m.updateUser(t.Context(), getMysqlAdmin(), user))
					assertMysqlAllowed(t, m, user, "SELECT 1")
				})
			}
		})
	}
}

// Stacked statements are disabled in the driver, so each payload extends a single statement.
func TestMysqlDoesNotRunInjectedSQL(t *testing.T) {
	admin := getMysqlAdmin()

	for _, mode := range []string{"default", "NO_BACKSLASH_ESCAPES"} {
		t.Run("password can't add an account in "+mode+" mode", func(t *testing.T) {
			m, user := newMysql()
			if mode != "default" {
				appendSQLMode(t, m, mode)
			}
			canary := &DatabaseUser{Username: uniqueName()}
			dropMysqlUserOnCleanup(t, m, canary)
			user.Password = "', " + canary.Username + " #"
			setupMysqlDatabase(t, m)
			setupMysqlUser(t, m, user)

			assert.False(t, m.isUserExist(t.Context(), admin, canary), "injected account exists")
		})
	}

	t.Run("user name can't grant access to another user", func(t *testing.T) {
		m, user := newMysql()
		setupMysqlDatabase(t, m)
		bystander := setupBystander(t, m)
		user.Username += "'@'%', '" + bystander.Username
		dropMysqlUserOnCleanup(t, m, user)

		assert.NoError(t, m.createOrUpdateUser(t.Context(), admin, user))
		assertMysqlDenied(t, m, bystander, "USE "+m.Database)
	})

	t.Run("database name can't grant access to another database", func(t *testing.T) {
		m, user := setupMysql(t)
		bystander := setupBystander(t, m)
		malicious := *m
		malicious.Database = m.Database + "`.* TO '" + bystander.Username + "'@'%' #"

		_ = malicious.setUserPermission(t.Context(), admin, user)
		assertMysqlDenied(t, m, bystander, "USE "+m.Database)
	})

	t.Run("extra privilege can't grant a role to another user", func(t *testing.T) {
		m, user := setupMysql(t)
		bystander := setupBystander(t, m)
		role := setupMysqlRole(t, m)
		user.ExtraPrivileges = []string{role + `" TO "` + bystander.Username + `" #`}

		assert.Error(t, m.setUserPermission(t.Context(), admin, user))
		assert.False(t, hasRole(t, m, bystander, role), "injected grant was executed")
	})
}

func TestMysqlHandlerLifecycle(t *testing.T) {
	admin := getMysqlAdmin()
	m, user := newMysql()

	require.NoError(t, CreateDatabase(t.Context(), m, admin))
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		assert.NoError(t, DeleteDatabase(ctx, m, admin))
		assert.NoError(t, DeleteUser(ctx, m, user, admin))
	})

	require.NoError(t, CreateOrUpdateUser(t.Context(), m, user, admin))
	assertMysqlAllowed(t, m, user, "SELECT 1")
}

func TestMysqlQueryAsUser(t *testing.T) {
	m, user := setupMysql(t)
	table := m.Database + ".test"
	assertMysqlAllowed(t, m, user,
		"CREATE TABLE "+table+" (id int, name varchar(255))",
		"INSERT INTO "+table+" VALUES (1, 'test')",
	)

	res, err := m.QueryAsUser(t.Context(), "SELECT name FROM "+table, user)
	require.NoError(t, err)
	assert.Equal(t, "test", res)

	_, err = m.QueryAsUser(t.Context(), "SELECT * FROM "+table, user)
	assert.Error(t, err, "a row with several columns can't be scanned into a string")
}

func TestMysqlList(t *testing.T) {
	m, user := setupMysql(t)

	databases, err := m.ListDatabases(t.Context(), getMysqlAdmin())
	require.NoError(t, err)
	assert.Contains(t, databases, m.Database)

	users, err := m.ListUsers(t.Context(), getMysqlAdmin())
	require.NoError(t, err)
	assert.Contains(t, users, user.Username)
}

func TestMysqlUnreachableServer(t *testing.T) {
	m, user := newMysql()
	m.Port = 1
	admin := getMysqlAdmin()

	assert.Error(t, m.createDatabase(t.Context(), admin))
	assert.Error(t, m.createOrUpdateUser(t.Context(), admin, user))
	assert.False(t, m.isUserExist(t.Context(), admin, user))
	assert.Error(t, m.execAsUser(t.Context(), "SELECT 1", user))
	_, err := m.QueryAsUser(t.Context(), "SELECT 1", user)
	assert.Error(t, err)
	_, err = m.GetServerVersion(t.Context(), admin)
	assert.Error(t, err)
	_, err = m.ListDatabases(t.Context(), admin)
	assert.Error(t, err)
	_, err = m.ListUsers(t.Context(), admin)
	assert.Error(t, err)
}

func TestMysqlGetServerVersion(t *testing.T) {
	m, _ := newMysql()

	version, err := m.GetServerVersion(t.Context(), getMysqlAdmin())
	require.NoError(t, err)
	assert.True(t, strings.Contains(version, "."), version)
}

func TestMysqlGetCredentials(t *testing.T) {
	m, user := newMysql()

	assert.Equal(t, Credentials{Name: m.Database, Username: user.Username, Password: user.Password},
		m.GetCredentials(t.Context(), user))
	assert.Equal(t, DatabaseAddress{Host: m.Host, Port: m.Port}, m.GetDatabaseAddress(t.Context()))
}

func TestMysqlSSLMode(t *testing.T) {
	for expected, m := range map[string]Mysql{
		"false":       {},
		"true":        {SSLEnabled: true},
		"skip-verify": {SSLEnabled: true, SkipCAVerify: true},
	} {
		assert.Equal(t, expected, m.sslMode())
	}
}

func TestMysqlParseAdminCredentials(t *testing.T) {
	m, _ := newMysql()

	for name, testCase := range map[string]struct {
		data     map[string][]byte
		expected *DatabaseUser
	}{
		"user and password": {
			data:     map[string][]byte{"user": []byte("admin"), "password": []byte("secret")},
			expected: &DatabaseUser{Username: "admin", Password: "secret"},
		},
		"mysql-root-password": {
			data:     map[string][]byte{"mysql-root-password": []byte("secret")},
			expected: &DatabaseUser{Username: "root", Password: "secret"},
		},
		"no password": {data: map[string][]byte{"unknown": []byte("wrong")}},
	} {
		t.Run(name, func(t *testing.T) {
			admin, err := m.ParseAdminCredentials(t.Context(), testCase.data)
			if testCase.expected == nil {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, testCase.expected, admin)
		})
	}
}

func TestUnitMysqlQuoting(t *testing.T) {
	assert.Equal(t, "`testdb`", mysqlQuoteIdentifier("testdb"))
	assert.Equal(t, "`user``x`", mysqlQuoteIdentifier("user`x"))
	assert.Equal(t, "'test'", mysqlQuoteLiteral("test"))
	assert.Equal(t, `'use''r'`, mysqlQuoteLiteral("use'r"))
	assert.Equal(t, `'use\\r'`, mysqlQuoteLiteral(`use\r`))
	assert.Equal(t, `'use\\''@x'`, mysqlQuoteLiteral(`use\'@x`))
}
