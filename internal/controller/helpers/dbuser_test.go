package helpers_test

import (
	"testing"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/db-operator/db-operator/v2/internal/controller/helpers"
	"github.com/stretchr/testify/assert"
	"k8s.io/utils/ptr"
)

func TestUnitCheckAllowedPrivileges(t *testing.T) {
	t.Parallel()
	allowedPrivileges := []kindav1.DbInstanceAllowedPrivileges{
		{NamespaceRegex: "default", Roles: []string{"readOnly"}},
		{NamespaceRegex: "test-*", Roles: []string{"readWrite"}},
	}
	t.Run("Allowed simple string", func(t *testing.T) {
		allowed, err := helpers.CheckAllowedPrivileges("readOnly", "default", allowedPrivileges)
		assert.NoError(t, err)
		assert.True(t, allowed)
	})
	t.Run("Not allowed simple string", func(t *testing.T) {
		allowed, err := helpers.CheckAllowedPrivileges("readOnly", "test-1", allowedPrivileges)
		assert.NoError(t, err)
		assert.False(t, allowed)
	})
	t.Run("Allowed regex", func(t *testing.T) {
		allowed, err := helpers.CheckAllowedPrivileges("readWrite", "test-1", allowedPrivileges)
		assert.NoError(t, err)
		assert.True(t, allowed)
	})
	t.Run("Not allowed simple regex", func(t *testing.T) {
		allowed, err := helpers.CheckAllowedPrivileges("readWrite", "default", allowedPrivileges)
		assert.NoError(t, err)
		assert.False(t, allowed)
	})
	t.Run("Not allowed simple regex one more time", func(t *testing.T) {
		allowed, err := helpers.CheckAllowedPrivileges("readWrite", "check", allowedPrivileges)
		assert.NoError(t, err)
		assert.False(t, allowed)
	})
	t.Run("Invalid regex", func(t *testing.T) {
		allowedPrivileges := []kindav1.DbInstanceAllowedPrivileges{
			{NamespaceRegex: "(abv", Roles: []string{"readOnly"}},
		}
		allowed, err := helpers.CheckAllowedPrivileges("readWrite", "check", allowedPrivileges)
		assert.Error(t, err)
		assert.False(t, allowed)
	})
}

func TestUnitCheckReplication(t *testing.T) {
	t.Parallel()
	allowedPrivileges := []kindav1.DbInstanceAllowedPrivileges{
		{NamespaceRegex: "^my-app$", Replication: true},
		{NamespaceRegex: "^default$", Roles: []string{"rds_replication"}},
	}
	t.Run("Not set", func(t *testing.T) {
		assert.NoError(t, helpers.CheckReplication(nil, "mysql", "default", nil))
	})
	t.Run("Allowed", func(t *testing.T) {
		assert.NoError(t, helpers.CheckReplication(ptr.To(true), "postgres", "my-app", allowedPrivileges))
	})
	t.Run("Not allowed in the namespace", func(t *testing.T) {
		err := helpers.CheckReplication(ptr.To(true), "postgres", "default", allowedPrivileges)
		assert.ErrorContains(t, err, "not allowed")
	})
	t.Run("Not allowed on the instance", func(t *testing.T) {
		err := helpers.CheckReplication(ptr.To(true), "postgres", "my-app", nil)
		assert.ErrorContains(t, err, "not allowed")
	})
	t.Run("Removing is always allowed", func(t *testing.T) {
		assert.NoError(t, helpers.CheckReplication(ptr.To(false), "postgres", "default", nil))
	})
	t.Run("Not postgres", func(t *testing.T) {
		for _, engine := range []string{"mysql", "clickhouse"} {
			for _, replication := range []bool{true, false} {
				err := helpers.CheckReplication(ptr.To(replication), engine, "my-app", allowedPrivileges)
				assert.ErrorContains(t, err, "only supported by postgres")
			}
		}
	})
	t.Run("Invalid regex", func(t *testing.T) {
		allowedPrivileges := []kindav1.DbInstanceAllowedPrivileges{
			{NamespaceRegex: "(abv", Replication: true},
		}
		assert.Error(t, helpers.CheckReplication(ptr.To(true), "postgres", "my-app", allowedPrivileges))
	})
}
