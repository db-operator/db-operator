package v1

import (
	"testing"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func TestUnitValidateAllowedPrivileges(t *testing.T) {
	t.Run("Valid values", func(t *testing.T) {
		privileges := []kindav1.DbInstanceAllowedPrivileges{
			{
				NamespaceRegex: "*-test",
				Roles: []string{
					"test",
					"readonly",
				},
			},
			{
				NamespaceRegex: "test",
				Roles:          []string{"test"},
			},
		}
		assert.NoError(t, validateAllowedPrivileges(privileges))
	})

	t.Run("Error: ALL PRIVILEGES", func(t *testing.T) {
		variations := []string{"ALL PRIVILEGES", "all privileges", "  all privileges  "}
		for _, variation := range variations {
			privileges := []kindav1.DbInstanceAllowedPrivileges{
				{
					NamespaceRegex: "test",
					Roles:          []string{variation},
				},
			}
			err := validateAllowedPrivileges(privileges)
			assert.Error(t, err)
			assert.ErrorIs(t, err, ErrAllPrivileges)
		}
	})
}

func TestUnitValidatePasswordValue(t *testing.T) {
	namespace := "default"
	name := "secret"
	key := "password"

	t.Run("Valid values", func(t *testing.T) {
		val := &kindav1.ValueSource{
			ValueFrom: &kindav1.ValueFrom{
				SecretKeyRef: &kindav1.SecretOrCMRef{
					Namespace: &namespace,
					Name:      &name,
					Key:       &key,
				},
			},
		}
		assert.NoError(t, validatePasswordValue(val))
	})

	t.Run("Error: valueFrom is nil", func(t *testing.T) {
		err := validatePasswordValue(nil)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrNilPassword)
	})

	t.Run("Error: password value", func(t *testing.T) {
		val := &kindav1.ValueSource{
			Value: &name,
		}

		err := validatePasswordValue(val)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrPasswordNotFromSec)
	})

	t.Run("Error: password from a configmap", func(t *testing.T) {
		val := &kindav1.ValueSource{
			ValueFrom: &kindav1.ValueFrom{
				ConfigMapKeyRef: &kindav1.SecretOrCMRef{
					Namespace: &namespace,
					Name:      &name,
					Key:       &key,
				},
			},
		}

		err := validatePasswordValue(val)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrPasswordNotFromSec)
	})
}

func TestUnitValidateSpec(t *testing.T) {
	t.Run("Valid spec", func(t *testing.T) {
		manifest := `
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: test
spec:
  auth:
    password:
      valueFrom:
        secret:
          key: password
          name: secret
          namespace: default
    username:
      valueFrom:
        secret:
          key: user
          name: secret
          namespace: default
  endpoint:
    host:
      valueFrom:
        configMap:
          key: host
          name: configmap
          namespace: default
    port:
      valueFrom:
        configMap:
          key: port
          name: configmap
          namespace: default
  engine: postgres
`

		dbin := &kindav1.DbInstance{}
		err := yaml.Unmarshal([]byte(manifest), &dbin)
		assert.NoError(t, err)
		assert.NoError(t, validateSpec(&dbin.Spec))
	})

	t.Run("Error: No auth", func(t *testing.T) {
		manifest := `
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: test
spec:
  engine: postgres
`

		dbin := &kindav1.DbInstance{}
		err := yaml.Unmarshal([]byte(manifest), &dbin)
		assert.NoError(t, err)
		err = validateSpec(&dbin.Spec)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrNilAuth)
	})

	t.Run("Error: No password", func(t *testing.T) {
		manifest := `
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: test
spec:
  auth:
    username:
      valueFrom:
        secret:
          key: user
          name: secret
          namespace: default
  endpoint:
    host:
      valueFrom:
        configMap:
          key: host
          name: configmap
          namespace: default
    port:
      valueFrom:
        configMap:
          key: port
          name: configmap
          namespace: default
  engine: postgres
`

		dbin := &kindav1.DbInstance{}
		err := yaml.Unmarshal([]byte(manifest), &dbin)
		assert.NoError(t, err)
		err = validateSpec(&dbin.Spec)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrNilPassword)
	})

	t.Run("Error: Wrong password", func(t *testing.T) {
		manifest := `
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: test
spec:
  auth:
    password:
      value: qwertyu9
    username:
      valueFrom:
        secret:
          key: user
          name: secret
          namespace: default
  endpoint:
    host:
      valueFrom:
        configMap:
          key: host
          name: configmap
          namespace: default
    port:
      valueFrom:
        configMap:
          key: port
          name: configmap
          namespace: default
  engine: postgres
`

		dbin := &kindav1.DbInstance{}
		err := yaml.Unmarshal([]byte(manifest), &dbin)
		assert.NoError(t, err)
		err = validateSpec(&dbin.Spec)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrPasswordNotFromSec)
	})

	t.Run("Error: Wrong privileges", func(t *testing.T) {
		manifest := `
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: test
spec:
  allowedPrivileges:
    - namespace: "*.test"
      roles:
        - ALL PRIVILEGES
  auth:
    password:
      value: qwertyu9
    username:
      valueFrom:
        secret:
          key: user
          name: secret
          namespace: default
  endpoint:
    host:
      valueFrom:
        configMap:
          key: host
          name: configmap
          namespace: default
    port:
      valueFrom:
        configMap:
          key: port
          name: configmap
          namespace: default
  engine: postgres
`

		dbin := &kindav1.DbInstance{}
		err := yaml.Unmarshal([]byte(manifest), &dbin)
		assert.NoError(t, err)
		err = validateSpec(&dbin.Spec)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrAllPrivileges)
	})
}

func legacyDbin() *kindav1.DbInstance {
	engine := "postgres"
	return &kindav1.DbInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "legacy",
			Finalizers: []string{metav1.FinalizerDeleteDependents},
		},
		Spec: kindav1.DbInstanceSpec{Engine: &engine},
	}
}

func TestUnitValidateUpdate(t *testing.T) {
	v := &DbInstanceCustomValidator{}

	t.Run("Metadata-only update on an invalid spec is allowed", func(t *testing.T) {
		oldObj := legacyDbin()
		newObj := oldObj.DeepCopy()
		newObj.Labels = map[string]string{"test": "label"}
		newObj.Finalizers = nil

		_, err := v.ValidateUpdate(t.Context(), oldObj, newObj)
		assert.NoError(t, err)
	})

	t.Run("Update on an object being deleted is allowed", func(t *testing.T) {
		oldObj := legacyDbin()
		now := metav1.Now()
		oldObj.DeletionTimestamp = &now
		newObj := oldObj.DeepCopy()
		newObj.Finalizers = nil
		newObj.Spec.AllowedPrivileges = []kindav1.DbInstanceAllowedPrivileges{{Roles: []string{"ALL PRIVILEGES"}}}

		_, err := v.ValidateUpdate(t.Context(), oldObj, newObj)
		assert.NoError(t, err)
	})

	t.Run("Error: spec change on an invalid spec is validated", func(t *testing.T) {
		oldObj := legacyDbin()
		newObj := oldObj.DeepCopy()
		newObj.Spec.AllowedPrivileges = []kindav1.DbInstanceAllowedPrivileges{{Roles: []string{"SELECT"}}}

		_, err := v.ValidateUpdate(t.Context(), oldObj, newObj)
		assert.ErrorIs(t, err, ErrNilAuth)
	})
}

func TestUnitValidateCreate(t *testing.T) {
	v := &DbInstanceCustomValidator{}

	t.Run("Error: nil auth doesn't panic", func(t *testing.T) {
		_, err := v.ValidateCreate(t.Context(), legacyDbin())
		assert.ErrorIs(t, err, ErrNilAuth)
	})
}
