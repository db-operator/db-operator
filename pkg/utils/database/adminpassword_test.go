package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUpdateAdminPasswordQueries(t *testing.T) {
	t.Parallel()

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, `ALTER ROLE "adm""in" WITH ENCRYPTED PASSWORD 'it''s';`, postgresUpdatePasswordQuery(`adm"in`, `it's`))
		assert.Equal(t, `ALTER ROLE "admin" WITH ENCRYPTED PASSWORD E'a\\b''c';`, postgresUpdatePasswordQuery("admin", `a\b'c`))
	})

	t.Run("mysql", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "ALTER USER `adm``in` IDENTIFIED BY 'it''s\\\\';", mysqlUpdatePasswordQuery("adm`in", `it's\`))
	})

	t.Run("clickhouse", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t,
			"ALTER USER `admin` IDENTIFIED WITH sha256_password BY 'it\\'s'",
			Clickhouse{}.updatePasswordQuery("admin", "it's"),
		)
		assert.Equal(t,
			"ALTER USER `admin` ON CLUSTER `main` IDENTIFIED WITH sha256_password BY 'x'",
			Clickhouse{Cluster: "main"}.updatePasswordQuery("admin", "x"),
		)
	})
}
