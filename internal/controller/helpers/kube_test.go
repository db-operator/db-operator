// Copyright 2026 DB-Operator Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package helpers_test

import (
	"context"
	"testing"

	kindav1beta1 "github.com/db-operator/db-operator/v2/api/v1beta1"
	"github.com/db-operator/db-operator/v2/internal/controller/helpers"
	"github.com/db-operator/db-operator/v2/pkg/consts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newKubeTestClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, kindav1beta1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func newKubeTestDbUser() *kindav1beta1.DbUser {
	return &kindav1beta1.DbUser{
		ObjectMeta: metav1.ObjectMeta{Name: "user", Namespace: "default", UID: "user-uid"},
	}
}

func newKubeTestSecret(labels map[string]string, refs ...metav1.OwnerReference) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:            "creds",
		Namespace:       "default",
		Labels:          labels,
		OwnerReferences: refs,
	}}
}

var dbUserClaim = map[string]string{
	consts.USED_BY_KIND_LABEL_KEY: "DbUser",
	consts.USED_BY_NAME_LABEL_KEY: "user",
}

func getKubeTestSecret(t *testing.T, c client.Client) *corev1.Secret {
	t.Helper()
	secret := &corev1.Secret{}
	require.NoError(t, c.Get(context.TODO(), client.ObjectKey{Namespace: "default", Name: "creds"}, secret))
	return secret
}

func TestUnitCreateOrUpdateOwned(t *testing.T) {
	ctx := context.TODO()

	t.Run("creates and claims a new object", func(t *testing.T) {
		c := newKubeTestClient(t)
		secret := newKubeTestSecret(nil)
		_, err := helpers.CreateOrUpdateOwned(ctx, c, newKubeTestDbUser(), false, secret, func() error {
			secret.Data = map[string][]byte{"key": []byte("value")}
			return nil
		})
		require.NoError(t, err)

		got := getKubeTestSecret(t, c)
		assert.Equal(t, dbUserClaim, got.Labels)
		assert.Equal(t, []byte("value"), got.Data["key"])
		assert.Empty(t, got.OwnerReferences)
	})

	t.Run("claims an unclaimed object and keeps its labels", func(t *testing.T) {
		c := newKubeTestClient(t, newKubeTestSecret(map[string]string{"app": "test"}))
		secret := newKubeTestSecret(nil)
		_, err := helpers.CreateOrUpdateOwned(ctx, c, newKubeTestDbUser(), false, secret, func() error { return nil })
		require.NoError(t, err)

		got := getKubeTestSecret(t, c)
		assert.Equal(t, "test", got.Labels["app"])
		assert.Equal(t, "DbUser", got.Labels[consts.USED_BY_KIND_LABEL_KEY])
	})

	t.Run("keeps the claim when mutate replaces labels", func(t *testing.T) {
		c := newKubeTestClient(t, newKubeTestSecret(dbUserClaim))
		secret := newKubeTestSecret(nil)
		_, err := helpers.CreateOrUpdateOwned(ctx, c, newKubeTestDbUser(), false, secret, func() error {
			secret.Labels = map[string]string{"app": "test"}
			return nil
		})
		require.NoError(t, err)

		got := getKubeTestSecret(t, c)
		assert.Equal(t, "test", got.Labels["app"])
		assert.Equal(t, "user", got.Labels[consts.USED_BY_NAME_LABEL_KEY])
	})

	t.Run("refuses an object claimed by another resource", func(t *testing.T) {
		claimedByOther := map[string]string{
			consts.USED_BY_KIND_LABEL_KEY: "Database",
			consts.USED_BY_NAME_LABEL_KEY: "db",
		}
		c := newKubeTestClient(t, newKubeTestSecret(claimedByOther))
		secret := newKubeTestSecret(nil)
		_, err := helpers.CreateOrUpdateOwned(ctx, c, newKubeTestDbUser(), false, secret, func() error {
			secret.Data = map[string][]byte{"key": []byte("value")}
			return nil
		})
		require.Error(t, err)

		got := getKubeTestSecret(t, c)
		assert.Equal(t, claimedByOther, got.Labels)
		assert.Empty(t, got.Data)
	})

	t.Run("sets an owner reference with cleanup", func(t *testing.T) {
		c := newKubeTestClient(t)
		_, err := helpers.CreateOrUpdateOwned(ctx, c, newKubeTestDbUser(), true, newKubeTestSecret(nil), func() error { return nil })
		require.NoError(t, err)

		got := getKubeTestSecret(t, c)
		require.Len(t, got.OwnerReferences, 1)
		assert.Equal(t, "DbUser", got.OwnerReferences[0].Kind)
		assert.Equal(t, "kinda.rocks/v1beta1", got.OwnerReferences[0].APIVersion)
		assert.Equal(t, "user-uid", string(got.OwnerReferences[0].UID))
	})

	t.Run("removes only its own owner reference without cleanup", func(t *testing.T) {
		own := metav1.OwnerReference{APIVersion: "kinda.rocks/v1beta1", Kind: "DbUser", Name: "user", UID: "user-uid"}
		other := metav1.OwnerReference{APIVersion: "v1", Kind: "ConfigMap", Name: "other", UID: "other-uid"}
		c := newKubeTestClient(t, newKubeTestSecret(dbUserClaim, own, other))
		_, err := helpers.CreateOrUpdateOwned(ctx, c, newKubeTestDbUser(), false, newKubeTestSecret(nil), func() error { return nil })
		require.NoError(t, err)

		got := getKubeTestSecret(t, c)
		assert.Equal(t, []metav1.OwnerReference{other}, got.OwnerReferences)
	})
}

func TestUnitReleaseOwned(t *testing.T) {
	ctx := context.TODO()

	t.Run("removes the claim and keeps the object", func(t *testing.T) {
		labels := map[string]string{"app": "test"}
		for k, v := range dbUserClaim {
			labels[k] = v
		}
		c := newKubeTestClient(t, newKubeTestSecret(labels))
		require.NoError(t, helpers.ReleaseOwned(ctx, c, newKubeTestDbUser(), newKubeTestSecret(nil)))

		got := getKubeTestSecret(t, c)
		assert.Equal(t, map[string]string{"app": "test"}, got.Labels)
	})

	t.Run("refuses an object claimed by another resource", func(t *testing.T) {
		claimedByOther := map[string]string{
			consts.USED_BY_KIND_LABEL_KEY: "DbUser",
			consts.USED_BY_NAME_LABEL_KEY: "another-user",
		}
		c := newKubeTestClient(t, newKubeTestSecret(claimedByOther))
		assert.Error(t, helpers.ReleaseOwned(ctx, c, newKubeTestDbUser(), newKubeTestSecret(nil)))

		got := getKubeTestSecret(t, c)
		assert.Equal(t, claimedByOther, got.Labels)
	})

	t.Run("returns not found for a missing object", func(t *testing.T) {
		c := newKubeTestClient(t)
		assert.Error(t, helpers.ReleaseOwned(ctx, c, newKubeTestDbUser(), newKubeTestSecret(nil)))
	})
}
