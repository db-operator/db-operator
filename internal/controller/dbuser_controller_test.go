/*
 * Copyright 2026 DB-Operator Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package controller

import (
	"context"
	"errors"
	"testing"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	kindav1beta1 "github.com/db-operator/db-operator/v2/api/v1beta1"
	commonhelper "github.com/db-operator/db-operator/v2/internal/helpers/common"
	"github.com/db-operator/db-operator/v2/pkg/consts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestUnitDbUserDeleteCredentials(t *testing.T) {
	dbcr := &kindav1beta1.Database{
		Status: kindav1beta1.DatabaseStatus{
			DatabaseName: "test-database",
			Engine:       "postgres",
		},
	}

	t.Run("uses the username recorded in status", func(t *testing.T) {
		dbusercr := &kindav1beta1.DbUser{
			Status: kindav1beta1.DbUserStatus{UserName: "status-user"},
		}

		creds, err := dbUserDeleteCredentials(dbusercr, dbcr, nil)
		require.NoError(t, err)
		assert.Equal(t, "test-database", creds.Name)
		assert.Equal(t, "status-user", creds.Username)
	})

	t.Run("uses the Secret for a legacy DbUser", func(t *testing.T) {
		dbusercr := &kindav1beta1.DbUser{}
		secret := &corev1.Secret{Data: map[string][]byte{
			"POSTGRES_DB":       []byte("secret-database"),
			"POSTGRES_USER":     []byte("secret-user"),
			"POSTGRES_PASSWORD": []byte("password"),
		}}

		creds, err := dbUserDeleteCredentials(dbusercr, dbcr, secret)
		require.NoError(t, err)
		assert.Equal(t, "test-database", creds.Name)
		assert.Equal(t, "secret-user", creds.Username)
	})

	t.Run("derives the username when the legacy Secret is missing", func(t *testing.T) {
		dbusercr := &kindav1beta1.DbUser{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "reader"},
		}

		creds, err := dbUserDeleteCredentials(dbusercr, dbcr, nil)
		require.NoError(t, err)
		assert.Equal(t, "test-reader", creds.Username)
	})

	t.Run("uses an existing username when the legacy Secret is missing", func(t *testing.T) {
		dbusercr := &kindav1beta1.DbUser{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "reader"},
			Spec:       kindav1beta1.DbUserSpec{ExistingUser: "existing-reader"},
		}

		creds, err := dbUserDeleteCredentials(dbusercr, dbcr, nil)
		require.NoError(t, err)
		assert.Equal(t, "existing-reader", creds.Username)
	})
}

func TestUnitDbUserAdminCredentials(t *testing.T) {
	instance := &kindav1.DbInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "test-instance"},
		Spec: kindav1.DbInstanceSpec{
			Auth: &kindav1.DbInstanceAuth{
				Username: &kindav1.ValueSource{Value: ptr.To("admin")},
				Password: &kindav1.ValueSource{ValueFrom: &kindav1.ValueFrom{
					SecretKeyRef: &kindav1.SecretOrCMRef{
						Namespace: ptr.To("databases"),
						Name:      ptr.To("admin-creds"),
						Key:       ptr.To("password"),
					},
				}},
			},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "admin-creds"},
		Data:       map[string][]byte{"password": []byte("secret-password")},
	}

	t.Run("reads the credentials from the DbInstance auth", func(t *testing.T) {
		r := &DbUserReconciler{Client: fake.NewClientBuilder().WithObjects(secret.DeepCopy()).Build()}

		admin, err := r.getAdminCredentials(context.TODO(), instance)
		require.NoError(t, err)
		assert.Equal(t, "admin", admin.Username)
		assert.Equal(t, "secret-password", admin.Password)
	})

	t.Run("fails when the password Secret is missing", func(t *testing.T) {
		r := &DbUserReconciler{Client: fake.NewClientBuilder().Build()}

		_, err := r.getAdminCredentials(context.TODO(), instance)
		assert.Error(t, err)
	})
}

func TestUnitIsDbUserInSync(t *testing.T) {
	secret := &corev1.Secret{Data: map[string][]byte{
		consts.POSTGRES_DB:       []byte("db"),
		consts.POSTGRES_USER:     []byte("user"),
		consts.POSTGRES_PASSWORD: []byte("password"),
	}}
	newSyncedDbUser := func() *kindav1beta1.DbUser {
		spec := kindav1beta1.DbUserSpec{
			DatabaseRef:     "db",
			AccessType:      "readWrite",
			ExtraPrivileges: []string{"role"},
			GrantToAdmin:    true,
		}
		return &kindav1beta1.DbUser{
			Spec: spec,
			Status: kindav1beta1.DbUserStatus{
				Status:          true,
				DatabaseName:    spec.DatabaseRef,
				AccessType:      spec.AccessType,
				ExtraPrivileges: spec.ExtraPrivileges,
				GrantToAdmin:    spec.GrantToAdmin,
				SecretChecksum:  commonhelper.GenerateChecksumSecretValue(secret),
			},
		}
	}

	assert.True(t, isDbUserInSync(newSyncedDbUser(), secret))

	tests := map[string]func(*kindav1beta1.DbUser){
		"not ready":               func(d *kindav1beta1.DbUser) { d.Status.Status = false },
		"database changed":        func(d *kindav1beta1.DbUser) { d.Spec.DatabaseRef = "other" },
		"access type changed":     func(d *kindav1beta1.DbUser) { d.Spec.AccessType = "readOnly" },
		"privileges changed":      func(d *kindav1beta1.DbUser) { d.Spec.ExtraPrivileges = []string{"other"} },
		"grant to admin changed":  func(d *kindav1beta1.DbUser) { d.Spec.GrantToAdmin = false },
		"existing user changed":   func(d *kindav1beta1.DbUser) { d.Spec.ExistingUser = "someone" },
		"secret checksum changed": func(d *kindav1beta1.DbUser) { d.Status.SecretChecksum = "old" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			dbusercr := newSyncedDbUser()
			change(dbusercr)
			assert.False(t, isDbUserInSync(dbusercr, secret))
		})
	}

	t.Run("templated entries don't affect the checksum", func(t *testing.T) {
		templated := secret.DeepCopy()
		templated.Data["CONNECTION_STRING"] = []byte("postgresql://...")
		assert.True(t, isDbUserInSync(newSyncedDbUser(), templated))
	})
}

func TestUnitFindDbUserForSecret(t *testing.T) {
	newSecret := func(labels map[string]string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "default", Labels: labels}}
	}

	requests := findDbUserForSecret(context.TODO(), newSecret(map[string]string{
		consts.USED_BY_KIND_LABEL_KEY: "DbUser",
		consts.USED_BY_NAME_LABEL_KEY: "user",
	}))
	assert.Equal(t, []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: "default", Name: "user"}}}, requests)

	assert.Empty(t, findDbUserForSecret(context.TODO(), newSecret(map[string]string{
		consts.USED_BY_KIND_LABEL_KEY: "Database",
		consts.USED_BY_NAME_LABEL_KEY: "db",
	})))
	assert.Empty(t, findDbUserForSecret(context.TODO(), newSecret(nil)))
}

func TestUnitDbUserSetConditionFalse(t *testing.T) {
	recorder := events.NewFakeRecorder(10)
	r := &DbUserReconciler{Recorder: recorder}
	dbusercr := &kindav1beta1.DbUser{}

	r.setConditionFalse(dbusercr, conditionTypeUserSynced, "SyncFailed", errors.New("first"))
	r.setConditionFalse(dbusercr, conditionTypeUserSynced, "SyncFailed", errors.New("second"))
	require.Len(t, recorder.Events, 1, "a retried failure must not emit another event")
	assert.Contains(t, <-recorder.Events, "first")

	condition := meta.FindStatusCondition(dbusercr.Status.Conditions, conditionTypeUserSynced)
	require.NotNil(t, condition)
	assert.Equal(t, "second", condition.Message)

	r.setConditionTrue(dbusercr, conditionTypeUserSynced, "UserSynced", "synced")
	r.setConditionFalse(dbusercr, conditionTypeUserSynced, "SyncFailed", errors.New("third"))
	assert.Len(t, recorder.Events, 1, "a new failure after a success must emit an event")
}

func TestUnitDbUserFinalizers(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, kindav1beta1.AddToScheme(scheme))

	stored := &kindav1beta1.DbUser{ObjectMeta: metav1.ObjectMeta{Name: "user", Namespace: "default"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stored).WithStatusSubresource(stored).Build()
	r := &DbUserReconciler{Client: c}

	dbusercr := &kindav1beta1.DbUser{}
	require.NoError(t, c.Get(context.TODO(), client.ObjectKeyFromObject(stored), dbusercr))
	dbusercr.Status.Created = true

	require.NoError(t, r.addFinalizer(context.TODO(), dbusercr, "dbuser.user"))
	assert.True(t, dbusercr.Status.Created, "patching metadata must not overwrite the status in memory")

	got := &kindav1beta1.DbUser{}
	require.NoError(t, c.Get(context.TODO(), client.ObjectKeyFromObject(stored), got))
	assert.Equal(t, []string{"dbuser.user"}, got.Finalizers)

	require.NoError(t, r.removeFinalizer(context.TODO(), got, "dbuser.user"))
	require.NoError(t, c.Get(context.TODO(), client.ObjectKeyFromObject(stored), got))
	assert.Empty(t, got.Finalizers)
}
