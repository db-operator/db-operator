package helpers

import (
	"fmt"
	"regexp"
	"slices"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/db-operator/db-operator/v2/pkg/consts"
)

// CheckAllowedPrivileges verifies whether a privilege can be assigned to a DbUser
func CheckAllowedPrivileges(role string, namespace string, allowedPrivileges []kindav1.DbInstanceAllowedPrivileges) (bool, error) {
	for _, rule := range allowedPrivileges {
		re, err := regexp.Compile(rule.NamespaceRegex)
		if err != nil {
			return false, err
		}

		if re.MatchString(namespace) {
			if slices.Contains(rule.Roles, role) {
				return true, nil
			}
		}
	}

	return false, nil
}

// CheckReplication returns an error if the replication attribute can't be changed.
// It's only supported by PostgreSQL, and setting it must be allowed on the instance.
func CheckReplication(replication *bool, engine string, namespace string, allowedPrivileges []kindav1.DbInstanceAllowedPrivileges) error {
	if replication == nil {
		return nil
	}
	if engine != consts.ENGINE_POSTGRES {
		return fmt.Errorf("replication is only supported by postgres, not %s", engine)
	}
	if !*replication {
		return nil
	}
	for _, rule := range allowedPrivileges {
		re, err := regexp.Compile(rule.NamespaceRegex)
		if err != nil {
			return err
		}
		if rule.Replication && re.MatchString(namespace) {
			return nil
		}
	}
	return fmt.Errorf("replication is not allowed on the instance in the namespace %s", namespace)
}
