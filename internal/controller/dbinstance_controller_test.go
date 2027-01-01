/*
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

package controller_test

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	_ "github.com/go-sql-driver/mysql"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	kindav1beta1 "github.com/db-operator/db-operator/v2/api/v1beta1"
	"github.com/db-operator/db-operator/v2/internal/controller"
	commonhelper "github.com/db-operator/db-operator/v2/internal/helpers/common"
	"github.com/db-operator/db-operator/v2/internal/utils/testutils"
	"github.com/db-operator/db-operator/v2/pkg/config"
	"github.com/db-operator/db-operator/v2/pkg/consts"
	"github.com/db-operator/db-operator/v2/pkg/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// dbInstanceTestOptions describe the database server the suite runs against.
// They are read from the environment, so the same suite runs against every engine:
//
//	TEST_DB_ENGINE: postgres, mysql or clickhouse; the suite is skipped when it's not set
//	TEST_DB_SSL:    true to connect with SSL
//
// Connection details come from the engine variables used by the other tests,
// such as POSTGRES_HOST or MYSQL_PASSWORD.
type dbInstanceTestOptions struct {
	Engine   string
	Host     string
	Port     uint16
	Username string
	Password string
	SSL      *kindav1.DbInstanceSSLConnection
}

func dbInstanceTestOptionsFromEnv(t *testing.T) dbInstanceTestOptions {
	t.Helper()
	engine, ok := os.LookupEnv("TEST_DB_ENGINE")
	if !ok {
		t.Skip("TEST_DB_ENGINE is not set")
	}

	var opts dbInstanceTestOptions
	switch engine {
	case "postgres":
		opts = dbInstanceTestOptions{
			Host:     test.GetPostgresHost(),
			Port:     test.GetPostgresPort(),
			Username: test.GetPostgresAdminUsername(),
			Password: test.GetPostgresAdminPassword(),
		}
	case "mysql":
		opts = dbInstanceTestOptions{
			Host:     test.GetMysqlHost(),
			Port:     test.GetMysqlPort(),
			Username: test.GetMysqlAdminUsername(),
			Password: test.GetMysqlAdminPassword(),
		}
	case "clickhouse":
		opts = dbInstanceTestOptions{
			Host:     test.GetClickhouseHost(),
			Port:     test.GetClickhousePort(),
			Username: test.GetClickhouseAdminUser(),
			Password: test.GetClickhouseAdminPassword(),
		}
	default:
		t.Fatalf("unknown TEST_DB_ENGINE: %s", engine)
	}
	opts.Engine = engine

	if raw, ok := os.LookupEnv("TEST_DB_SSL"); ok {
		enabled, err := strconv.ParseBool(raw)
		require.NoError(t, err, "TEST_DB_SSL must be a bool")
		if enabled {
			opts.SSL = &kindav1.DbInstanceSSLConnection{Enabled: true, SkipVerify: true}
		}
	}
	return opts
}

// dbInstanceFixture holds a DbInstance and the objects it references.
// Every fixture gets a unique name, so tests don't share any objects.
type dbInstanceFixture struct {
	Name       string
	Namespace  *corev1.Namespace
	Secret     *corev1.Secret
	ConfigMap  *corev1.ConfigMap
	DbInstance *kindav1.DbInstance
}

func newDbInstanceFixture(opts dbInstanceTestOptions) *dbInstanceFixture {
	name := "dbin-" + utilrand.String(8)
	return &dbInstanceFixture{
		Name:      name,
		Namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}},
		Secret: &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: name},
			Data: map[string][]byte{
				"username": []byte(opts.Username),
				"password": []byte(opts.Password),
			},
		},
		ConfigMap: &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: name},
			Data: map[string]string{
				"host": opts.Host,
				"port": strconv.FormatUint(uint64(opts.Port), 10),
			},
		},
		DbInstance: &kindav1.DbInstance{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kindav1.DbInstanceSpec{
				Engine: ptr.To(opts.Engine),
				Auth: &kindav1.DbInstanceAuth{
					Username: secretKeyRef(name, name, "username"),
					Password: secretKeyRef(name, name, "password"),
				},
				Endpoint: &kindav1.DbInstanceEndpoint{
					Host:          configMapKeyRef(name, name, "host"),
					Port:          configMapKeyRef(name, name, "port"),
					SSLConnection: opts.SSL,
				},
			},
		},
	}
}

func secretKeyRef(namespace, name, key string) *kindav1.ValueSource {
	return &kindav1.ValueSource{ValueFrom: &kindav1.ValueFrom{
		SecretKeyRef: &kindav1.SecretOrCMRef{Namespace: &namespace, Name: &name, Key: &key},
	}}
}

func configMapKeyRef(namespace, name, key string) *kindav1.ValueSource {
	return &kindav1.ValueSource{ValueFrom: &kindav1.ValueFrom{
		ConfigMapKeyRef: &kindav1.SecretOrCMRef{Namespace: &namespace, Name: &name, Key: &key},
	}}
}

// create creates the objects of the fixture and deletes them after the test.
// Tests can change objects, or set the secret or the configmap to nil, before calling it.
func (f *dbInstanceFixture) create(t *testing.T, c client.Client) {
	t.Helper()
	objects := []client.Object{f.Namespace}
	if f.Secret != nil {
		objects = append(objects, f.Secret)
	}
	if f.ConfigMap != nil {
		objects = append(objects, f.ConfigMap)
	}
	objects = append(objects, f.DbInstance)

	// envtest doesn't run the namespace controller, so objects are deleted one by one
	for _, obj := range objects {
		require.NoError(t, c.Create(t.Context(), obj))
		t.Cleanup(func() {
			assert.NoError(t, client.IgnoreNotFound(c.Delete(context.Background(), obj)))
		})
	}
}

func (f *dbInstanceFixture) request() reconcile.Request {
	return reconcile.Request{NamespacedName: types.NamespacedName{Name: f.Name}}
}

// reconcileDbInstance runs one reconciliation and returns its result and the DbInstance it left behind
func reconcileDbInstance(t *testing.T, r *controller.DbInstanceReconciler, f *dbInstanceFixture) (reconcile.Result, *kindav1.DbInstance, error) {
	t.Helper()
	res, err := r.Reconcile(t.Context(), f.request())
	dbin := &kindav1.DbInstance{}
	require.NoError(t, r.Get(t.Context(), f.request().NamespacedName, dbin))
	return res, dbin, err
}

// setSecretPassword reads the secret first, because the reconciliation labels it
func setSecretPassword(t *testing.T, c client.Client, secret *corev1.Secret, password string) {
	t.Helper()
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(secret), secret))
	secret.Data["password"] = []byte(password)
	require.NoError(t, c.Update(t.Context(), secret))
}

func assertCondition(t *testing.T, dbin *kindav1.DbInstance, conditionType string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	condition := meta.FindStatusCondition(dbin.Status.Conditions, conditionType)
	if !assert.NotNil(t, condition, "condition %s is not set", conditionType) {
		return
	}
	assert.Equal(t, status, condition.Status, "condition %s: %s", conditionType, condition.Message)
	assert.Equal(t, reason, condition.Reason, "condition %s", conditionType)
}

// assertWarningEvent checks that the reconciler has emitted a warning with the reason.
// Events are emitted synchronously, so they are in the channel by the time Reconcile returns.
func assertWarningEvent(t *testing.T, r *controller.DbInstanceReconciler, reason string) {
	t.Helper()
	recorder := r.Recorder.(*events.FakeRecorder)
	var emitted []string
	for {
		select {
		case event := <-recorder.Events:
			if strings.HasPrefix(event, corev1.EventTypeWarning+" "+reason+" ") {
				return
			}
			emitted = append(emitted, event)
		default:
			t.Errorf("no warning event with reason %s, emitted: %v", reason, emitted)
			return
		}
	}
}

// createAdminWithoutUserListAccess creates a server user that passes the health check,
// but isn't allowed to list users. The admin user of Postgres can always read pg_roles,
// so the test is skipped there.
func createAdminWithoutUserListAccess(t *testing.T, opts dbInstanceTestOptions) (string, string) {
	t.Helper()
	username := "limited_" + utilrand.String(8)
	password := utilrand.String(16)

	var db *sql.DB
	var setup, cleanup []string
	switch opts.Engine {
	case "mysql":
		tlsMode := "false"
		if opts.SSL != nil {
			tlsMode = "skip-verify"
		}
		var err error
		db, err = sql.Open("mysql", fmt.Sprintf("%s:%s@tcp(%s:%d)/?tls=%s", opts.Username, opts.Password, opts.Host, opts.Port, tlsMode))
		require.NoError(t, err)
		// Any privilege in the mysql database lets the health check run USE mysql
		setup = []string{
			fmt.Sprintf("CREATE USER '%s'@'%%' IDENTIFIED BY '%s'", username, password),
			fmt.Sprintf("GRANT SELECT ON mysql.db TO '%s'@'%%'", username),
		}
		cleanup = []string{fmt.Sprintf("DROP USER IF EXISTS '%s'@'%%'", username)}
	case "clickhouse":
		chOpts := &clickhouse.Options{
			Addr: []string{fmt.Sprintf("%s:%d", opts.Host, opts.Port)},
			Auth: clickhouse.Auth{Username: opts.Username, Password: opts.Password},
		}
		if opts.SSL != nil {
			chOpts.TLS = &tls.Config{InsecureSkipVerify: true}
		}
		db = clickhouse.OpenDB(chOpts)
		// Any grant in the system database makes it visible to the health check
		setup = []string{
			fmt.Sprintf("CREATE USER %s IDENTIFIED BY '%s'", username, password),
			fmt.Sprintf("GRANT SELECT ON system.one TO %s", username),
		}
		cleanup = []string{"DROP USER IF EXISTS " + username}
	default:
		t.Skipf("users can always be listed on %s", opts.Engine)
	}

	t.Cleanup(func() {
		for _, query := range cleanup {
			_, err := db.ExecContext(context.Background(), query)
			assert.NoError(t, err)
		}
		assert.NoError(t, db.Close())
	})
	for _, query := range setup {
		_, err := db.ExecContext(t.Context(), query)
		require.NoError(t, err)
	}
	return username, password
}

func TestControllersDbInstance(t *testing.T) {
	opts := dbInstanceTestOptionsFromEnv(t)
	env := testutils.BootstrapTestEnv(t)
	c := env.Client

	interval := 5 * time.Second
	defaultConf := config.Config{DatabaseAwareness: true, ServerVersionTTL: time.Hour}
	newReconcilerWithClient := func(c client.Client, conf config.Config) *controller.DbInstanceReconciler {
		return &controller.DbInstanceReconciler{
			Client:   c,
			Interval: interval,
			Conf:     &conf,
			Recorder: events.NewFakeRecorder(100),
		}
	}
	newReconciler := func(conf config.Config) *controller.DbInstanceReconciler {
		return newReconcilerWithClient(c, conf)
	}
	// failingClient returns a client that fails the calls intercepted by funcs
	failingClient := func(funcs interceptor.Funcs) client.Client {
		watchClient, err := client.NewWithWatch(env.Config, client.Options{Scheme: c.Scheme()})
		require.NoError(t, err)
		return interceptor.NewClient(watchClient, funcs)
	}
	r := newReconciler(defaultConf)

	t.Run("a missing DbInstance is ignored", func(t *testing.T) {
		res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "missing"}})
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)
	})

	t.Run("becomes ready", func(t *testing.T) {
		f := newDbInstanceFixture(opts)
		f.create(t, c)

		res, dbin, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Equal(t, reconcile.Result{RequeueAfter: interval}, res)

		assert.True(t, dbin.Status.Ready)
		assertCondition(t, dbin, "CredentialsFound", metav1.ConditionTrue, "CredentialsAvailable")
		assertCondition(t, dbin, "EndpointFound", metav1.ConditionTrue, "EndpointDataAvailable")
		assertCondition(t, dbin, "Healthy", metav1.ConditionTrue, "InstanceAvailable")
		assertCondition(t, dbin, "ServerInspected", metav1.ConditionTrue, "ServerInspected")
		assertCondition(t, dbin, "ResourcesSynced", metav1.ConditionTrue, "ResourcesSynced")
		assert.Nil(t, meta.FindStatusCondition(dbin.Status.Conditions, "GrantRulesVerified"), "grant rules are not configured")

		assert.Equal(t, opts.Engine, dbin.Status.Engine)
		assert.Equal(t, commonhelper.OperatorVersion, dbin.Status.OperatorVersion)
		assert.NotEmpty(t, dbin.Status.Version)
		assert.Equal(t, opts.Host, dbin.Status.MainEndpoint.Host)
		assert.Equal(t, opts.Port, dbin.Status.MainEndpoint.Port)
		assert.Equal(t, opts.SSL != nil, dbin.Status.MainEndpoint.SSLConnection.Enabled)
		assert.Empty(t, dbin.Status.NamespaceFilters)
		assert.Empty(t, dbin.Status.GrantRules)
	})

	t.Run("labels and watches referenced resources", func(t *testing.T) {
		f := newDbInstanceFixture(opts)
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Len(t, dbin.Status.WatchedResources, 2)

		secret := &corev1.Secret{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.Secret), secret))
		assert.Equal(t, f.Name, secret.Labels[consts.DBINSTANCE_NAME_LABEL_KEY])
		configMap := &corev1.ConfigMap{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.ConfigMap), configMap))
		assert.Equal(t, f.Name, configMap.Labels[consts.DBINSTANCE_NAME_LABEL_KEY])

		t.Run("and releases the ones that are no longer referenced", func(t *testing.T) {
			newSecret := f.Secret.DeepCopy()
			newSecret.ObjectMeta = metav1.ObjectMeta{Name: f.Name + "-new", Namespace: f.Name}
			require.NoError(t, c.Create(t.Context(), newSecret))

			dbin.Spec.Auth.Username = secretKeyRef(f.Name, newSecret.Name, "username")
			dbin.Spec.Auth.Password = secretKeyRef(f.Name, newSecret.Name, "password")
			require.NoError(t, c.Update(t.Context(), dbin))

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.Len(t, dbin.Status.WatchedResources, 2)

			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.Secret), secret))
			assert.NotContains(t, secret.Labels, consts.DBINSTANCE_NAME_LABEL_KEY)
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(newSecret), secret))
			assert.Equal(t, f.Name, secret.Labels[consts.DBINSTANCE_NAME_LABEL_KEY])
		})
	})

	t.Run("credentials secret is missing", func(t *testing.T) {
		r := newReconciler(defaultConf)
		f := newDbInstanceFixture(opts)
		secret := f.Secret
		f.Secret = nil
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.Error(t, err)
		assert.False(t, dbin.Status.Ready)
		assertCondition(t, dbin, "CredentialsFound", metav1.ConditionFalse, "CredentialsUnavailable")
		assertWarningEvent(t, r, "CredentialsUnavailable")

		t.Run("and recovers when it's created", func(t *testing.T) {
			f.Secret = secret
			require.NoError(t, c.Create(t.Context(), f.Secret))

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.True(t, dbin.Status.Ready)
			assertCondition(t, dbin, "CredentialsFound", metav1.ConditionTrue, "CredentialsAvailable")
		})
	})

	t.Run("endpoint configmap is missing", func(t *testing.T) {
		r := newReconciler(defaultConf)
		f := newDbInstanceFixture(opts)
		f.ConfigMap = nil
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.Error(t, err)
		assert.False(t, dbin.Status.Ready)
		assertCondition(t, dbin, "CredentialsFound", metav1.ConditionTrue, "CredentialsAvailable")
		assertCondition(t, dbin, "EndpointFound", metav1.ConditionFalse, "EndpointDataUnavailable")
		assertWarningEvent(t, r, "EndpointDataUnavailable")
	})

	t.Run("instance is not reachable", func(t *testing.T) {
		r := newReconciler(defaultConf)
		f := newDbInstanceFixture(opts)
		// Nothing listens on the discard port
		f.ConfigMap.Data["port"] = "9"
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.Error(t, err)
		assert.False(t, dbin.Status.Ready)
		assertCondition(t, dbin, "Healthy", metav1.ConditionFalse, "InstanceNotAvailable")
		assertWarningEvent(t, r, "InstanceNotAvailable")
	})

	t.Run("password becomes wrong", func(t *testing.T) {
		f := newDbInstanceFixture(opts)
		f.create(t, c)
		_, _, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)

		setSecretPassword(t, c, f.Secret, "wrong-password")

		// The server version is still cached, so only the health check fails, which is retried with the interval
		res, dbin, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Equal(t, reconcile.Result{RequeueAfter: interval}, res)
		assert.False(t, dbin.Status.Ready)
		assertCondition(t, dbin, "Healthy", metav1.ConditionFalse, "InstanceNotAvailable")

		t.Run("and recovers when it's fixed", func(t *testing.T) {
			setSecretPassword(t, c, f.Secret, opts.Password)

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.True(t, dbin.Status.Ready)
			assertCondition(t, dbin, "Healthy", metav1.ConditionTrue, "InstanceAvailable")
		})
	})

	t.Run("grant rules", func(t *testing.T) {
		t.Run("with an existing role", func(t *testing.T) {
			f := newDbInstanceFixture(opts)
			rules := []*kindav1.DbInstanceGrantRule{{NamespaceRegex: ".*", Role: opts.Username, AccessLevel: "readOnly"}}
			f.DbInstance.Spec.GrantRules = rules
			f.create(t, c)

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.True(t, dbin.Status.Ready)
			assertCondition(t, dbin, "GrantRulesVerified", metav1.ConditionTrue, "GrantRulesConfigured")
			assert.Equal(t, rules, dbin.Status.GrantRules)
		})

		t.Run("with a missing role", func(t *testing.T) {
			r := newReconciler(defaultConf)
			f := newDbInstanceFixture(opts)
			f.DbInstance.Spec.GrantRules = []*kindav1.DbInstanceGrantRule{{NamespaceRegex: ".*", Role: "missing-role", AccessLevel: "readOnly"}}
			f.create(t, c)

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.Error(t, err)
			assert.False(t, dbin.Status.Ready)
			assertCondition(t, dbin, "GrantRulesVerified", metav1.ConditionFalse, "RoleNotFound")
			assertWarningEvent(t, r, "RoleNotFound")
		})
	})

	t.Run("namespace filters are reflected in the status", func(t *testing.T) {
		f := newDbInstanceFixture(opts)
		f.DbInstance.Spec.NamespaceFilters = []string{"team-a", "team-b"}
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Equal(t, []string{"team-a", "team-b"}, dbin.Status.NamespaceFilters)
	})

	t.Run("database awareness", func(t *testing.T) {
		t.Run("enabled", func(t *testing.T) {
			f := newDbInstanceFixture(opts)
			f.create(t, c)

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.NotEmpty(t, dbin.Status.ServerStatus.Databases)
			assert.Equal(t, len(dbin.Status.ServerStatus.Databases), dbin.Status.ServerStatus.DatabasesCount)
			assert.Contains(t, dbin.Status.ServerStatus.Users, opts.Username)
		})

		t.Run("disabled", func(t *testing.T) {
			f := newDbInstanceFixture(opts)
			f.create(t, c)

			r := newReconciler(config.Config{DatabaseAwareness: false, ServerVersionTTL: time.Hour})
			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.Empty(t, dbin.Status.ServerStatus.Databases)
			assert.Zero(t, dbin.Status.ServerStatus.DatabasesCount)
			assert.Empty(t, dbin.Status.ServerStatus.Users)
		})
	})

	t.Run("managed databases are counted", func(t *testing.T) {
		f := newDbInstanceFixture(opts)
		f.create(t, c)

		newDatabase := func(name string, ready bool) {
			db := &kindav1beta1.Database{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: f.Name},
				Spec:       kindav1beta1.DatabaseSpec{Instance: f.Name, SecretName: name},
			}
			require.NoError(t, c.Create(t.Context(), db))
			t.Cleanup(func() { assert.NoError(t, client.IgnoreNotFound(c.Delete(context.Background(), db))) })
			db.Status.Status = ready
			require.NoError(t, c.Status().Update(t.Context(), db))
		}
		newDatabase("ready", true)
		newDatabase("not-ready", false)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Equal(t, 1, dbin.Status.ServerStatus.ManagedDatabasesCount)
	})

	t.Run("admin can't list users", func(t *testing.T) {
		username, password := createAdminWithoutUserListAccess(t, opts)

		t.Run("a ready instance becomes not ready", func(t *testing.T) {
			r := newReconciler(defaultConf)
			f := newDbInstanceFixture(opts)
			f.create(t, c)
			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			require.True(t, dbin.Status.Ready)

			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.Secret), f.Secret))
			f.Secret.Data["username"] = []byte(username)
			f.Secret.Data["password"] = []byte(password)
			require.NoError(t, c.Update(t.Context(), f.Secret))

			_, dbin, err = reconcileDbInstance(t, r, f)
			require.Error(t, err)
			assert.False(t, dbin.Status.Ready)
			assertCondition(t, dbin, "Healthy", metav1.ConditionTrue, "InstanceAvailable")
			assertCondition(t, dbin, "ServerInspected", metav1.ConditionFalse, "ServerInspectionFailed")
			assertWarningEvent(t, r, "ServerInspectionFailed")
		})

		t.Run("users aren't listed when nothing needs them", func(t *testing.T) {
			r := newReconciler(config.Config{DatabaseAwareness: false, ServerVersionTTL: time.Hour})
			f := newDbInstanceFixture(opts)
			f.Secret.Data["username"] = []byte(username)
			f.Secret.Data["password"] = []byte(password)
			f.create(t, c)

			_, dbin, err := reconcileDbInstance(t, r, f)
			require.NoError(t, err)
			assert.True(t, dbin.Status.Ready)
			assertCondition(t, dbin, "ServerInspected", metav1.ConditionTrue, "ServerInspected")
		})
	})

	t.Run("databases in the cluster can't be listed", func(t *testing.T) {
		r := newReconcilerWithClient(failingClient(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*kindav1beta1.DatabaseList); ok {
					return errors.New("list is failing")
				}
				return c.List(ctx, list, opts...)
			},
		}), defaultConf)
		f := newDbInstanceFixture(opts)
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.Error(t, err)
		assert.False(t, dbin.Status.Ready)
		assertCondition(t, dbin, "ResourcesSynced", metav1.ConditionFalse, "DatabasesNotListed")
		assertWarningEvent(t, r, "DatabasesNotListed")
	})

	t.Run("referenced resources can't be labeled", func(t *testing.T) {
		r := newReconcilerWithClient(failingClient(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return k8serrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, obj.GetName(), errors.New("not allowed"))
				}
				return c.Update(ctx, obj, opts...)
			},
		}), defaultConf)
		f := newDbInstanceFixture(opts)
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.Error(t, err)
		assert.False(t, dbin.Status.Ready)
		assertCondition(t, dbin, "ResourcesSynced", metav1.ConditionFalse, "ReferencesNotLabeled")
		assertWarningEvent(t, r, "ReferencesNotLabeled")
	})

	t.Run("server version is cached until its TTL expires", func(t *testing.T) {
		ttl := 2 * time.Second
		r := newReconciler(config.Config{ServerVersionTTL: ttl})
		f := newDbInstanceFixture(opts)
		f.create(t, c)

		_, dbin, err := reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		firstTTL := dbin.Status.VersionTTL
		assert.InDelta(t, time.Now().Add(ttl).Unix(), firstTTL, 1)

		_, dbin, err = reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Equal(t, firstTTL, dbin.Status.VersionTTL, "the version must not be fetched again before the TTL expires")

		time.Sleep(ttl + time.Second)
		_, dbin, err = reconcileDbInstance(t, r, f)
		require.NoError(t, err)
		assert.Greater(t, dbin.Status.VersionTTL, firstTTL, "the version must be fetched again after the TTL expires")
	})
}
