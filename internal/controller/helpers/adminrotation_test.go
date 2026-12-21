package helpers_test

import (
	"context"
	"errors"
	"testing"
	"time"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/db-operator/db-operator/v2/internal/controller/helpers"
	"github.com/db-operator/db-operator/v2/pkg/consts"
	"github.com/db-operator/db-operator/v2/pkg/utils/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// fakeServer accepts one password for the admin, like a real database.
type fakeServer struct {
	password string
	failSet  bool
}

func (s *fakeServer) CheckStatus(_ context.Context, user *database.DatabaseUser) error {
	if user.Password != s.password {
		return errors.New("access denied")
	}
	return nil
}

func (s *fakeServer) UpdateAdminPassword(ctx context.Context, admin *database.DatabaseUser, newPassword string) error {
	if err := s.CheckStatus(ctx, admin); err != nil {
		return err
	}
	if s.failSet {
		return errors.New("server is busy")
	}
	s.password = newPassword
	return nil
}

var (
	secretRef = types.NamespacedName{Name: "main-admin", Namespace: "db-operator"}
	t0        = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

func str(s string) *string { return &s }

func setup(t *testing.T, objs ...client.Object) (client.Client, *runtime.Scheme, *kindav1.DbInstance) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, kindav1.AddToScheme(scheme))
	dbin := &kindav1.DbInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "main", UID: "uid-1"},
		Spec: kindav1.DbInstanceSpec{Auth: &kindav1.DbInstanceAuth{
			Username: &kindav1.ValueSource{Value: str("admin")},
			Password: &kindav1.ValueSource{Value: str("initial")},
			Rotation: &kindav1.DbInstanceAuthRotation{
				Enabled:  true,
				Interval: metav1.Duration{Duration: 24 * time.Hour},
				Secret:   &kindav1.DbInstanceManagedSecret{Name: secretRef.Name, Namespace: secretRef.Namespace},
			},
		}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return c, scheme, dbin
}

func managedSecret(password, pending string, rotated time.Time) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretRef.Name, Namespace: secretRef.Namespace},
		Data: map[string][]byte{
			helpers.AdminSecretUsernameKey: []byte("admin"),
			helpers.AdminSecretPasswordKey: []byte(password),
		},
	}
	if pending != "" {
		s.Data[helpers.AdminSecretPendingKey] = []byte(pending)
	}
	if !rotated.IsZero() {
		s.Annotations = map[string]string{helpers.AdminSecretRotatedAnnotation: rotated.Format(time.RFC3339)}
	}
	return s
}

func getSecret(t *testing.T, c client.Client) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{}
	require.NoError(t, c.Get(t.Context(), secretRef, s))
	return s
}

func TestReconcileAdminCredentials(t *testing.T) {
	t.Parallel()

	t.Run("the first reconcile creates the secret from the configured credentials and rotates", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t)
		srv := &fakeServer{password: "initial"}

		res, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, t0)
		require.NoError(t, err)

		secret := getSecret(t, c)
		assert.NotEqual(t, "initial", srv.password)
		assert.Equal(t, srv.password, string(secret.Data[helpers.AdminSecretPasswordKey]))
		assert.Equal(t, "admin", string(secret.Data[helpers.AdminSecretUsernameKey]))
		assert.NotContains(t, secret.Data, helpers.AdminSecretPendingKey)
		assert.Equal(t, dbin.Name, secret.Labels[consts.DBINSTANCE_NAME_LABEL_KEY])
		require.Len(t, secret.OwnerReferences, 1)
		assert.Equal(t, "main", secret.OwnerReferences[0].Name)
		assert.Equal(t, srv.password, res.Admin.Password)
		assert.Equal(t, t0, res.LastRotation)
		assert.Equal(t, t0.Add(24*time.Hour), res.NextRotation)
	})

	t.Run("nothing happens before the interval is over", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t, managedSecret("current", "", t0))
		srv := &fakeServer{password: "current"}

		res, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, t0.Add(23*time.Hour))
		require.NoError(t, err)
		assert.Equal(t, "current", srv.password)
		assert.Equal(t, "current", res.Admin.Password)
		assert.Equal(t, "current", string(getSecret(t, c).Data[helpers.AdminSecretPasswordKey]))
	})

	t.Run("the password is rotated when the interval is over", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t, managedSecret("current", "", t0))
		srv := &fakeServer{password: "current"}
		now := t0.Add(24 * time.Hour)

		res, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, now)
		require.NoError(t, err)
		assert.NotEqual(t, "current", srv.password)
		assert.Equal(t, srv.password, string(getSecret(t, c).Data[helpers.AdminSecretPasswordKey]))
		assert.Equal(t, now, res.LastRotation)
	})

	t.Run("a rotation interrupted before the server was changed is finished", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t, managedSecret("current", "next", t0))
		srv := &fakeServer{password: "current"}

		res, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, t0.Add(time.Hour))
		require.NoError(t, err)
		assert.Equal(t, "next", srv.password)
		assert.Equal(t, "next", res.Admin.Password)
		secret := getSecret(t, c)
		assert.Equal(t, "next", string(secret.Data[helpers.AdminSecretPasswordKey]))
		assert.NotContains(t, secret.Data, helpers.AdminSecretPendingKey)
	})

	t.Run("a rotation interrupted after the server was changed is finished", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t, managedSecret("current", "next", t0))
		srv := &fakeServer{password: "next"}

		res, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, t0.Add(time.Hour))
		require.NoError(t, err)
		assert.Equal(t, "next", res.Admin.Password)
		secret := getSecret(t, c)
		assert.Equal(t, "next", string(secret.Data[helpers.AdminSecretPasswordKey]))
		assert.NotContains(t, secret.Data, helpers.AdminSecretPendingKey)
	})

	t.Run("neither password working is an error that changes nothing", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t, managedSecret("current", "next", t0))
		srv := &fakeServer{password: "someone else changed it"}

		_, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, t0.Add(time.Hour))
		require.Error(t, err)
		secret := getSecret(t, c)
		assert.Equal(t, "current", string(secret.Data[helpers.AdminSecretPasswordKey]))
		assert.Equal(t, "next", string(secret.Data[helpers.AdminSecretPendingKey]))
	})

	t.Run("a failing server keeps the new password stored and the next reconcile completes", func(t *testing.T) {
		t.Parallel()
		c, scheme, dbin := setup(t, managedSecret("current", "", t0))
		srv := &fakeServer{password: "current", failSet: true}
		now := t0.Add(25 * time.Hour)

		_, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, now)
		require.Error(t, err)
		secret := getSecret(t, c)
		pending := string(secret.Data[helpers.AdminSecretPendingKey])
		assert.NotEmpty(t, pending)
		assert.Equal(t, "current", string(secret.Data[helpers.AdminSecretPasswordKey]))

		srv.failSet = false
		res, err := helpers.ReconcileAdminCredentials(t.Context(), c, scheme, dbin, srv, now.Add(time.Minute))
		require.NoError(t, err)
		assert.Equal(t, pending, srv.password)
		assert.Equal(t, pending, res.Admin.Password)
	})
}

func TestAdminCredentials(t *testing.T) {
	t.Parallel()

	t.Run("without rotation the configured credentials are used", func(t *testing.T) {
		t.Parallel()
		c, _, dbin := setup(t, managedSecret("managed", "", t0))
		dbin.Spec.Auth.Rotation = nil
		got, err := helpers.AdminCredentials(t.Context(), c, dbin)
		require.NoError(t, err)
		assert.Equal(t, &database.DatabaseUser{Username: "admin", Password: "initial"}, got)
	})

	t.Run("with rotation the managed secret wins", func(t *testing.T) {
		t.Parallel()
		c, _, dbin := setup(t, managedSecret("managed", "", t0))
		got, err := helpers.AdminCredentials(t.Context(), c, dbin)
		require.NoError(t, err)
		assert.Equal(t, &database.DatabaseUser{Username: "admin", Password: "managed"}, got)
	})

	t.Run("with rotation but no managed secret yet the configured credentials are used", func(t *testing.T) {
		t.Parallel()
		c, _, dbin := setup(t)
		got, err := helpers.AdminCredentials(t.Context(), c, dbin)
		require.NoError(t, err)
		assert.Equal(t, &database.DatabaseUser{Username: "admin", Password: "initial"}, got)
	})
}
