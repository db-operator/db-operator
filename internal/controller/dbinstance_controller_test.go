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
	"fmt"
	"os/exec"
	"strconv"
	"testing"
	"time"

	commonhelper "github.com/db-operator/db-operator/v2/internal/helpers/common"
	"github.com/db-operator/db-operator/v2/internal/utils/testutils"
	"github.com/db-operator/db-operator/v2/pkg/config"
	"github.com/db-operator/db-operator/v2/pkg/test"
	. "github.com/onsi/ginkgo/v2"
	"github.com/stretchr/testify/assert"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/db-operator/db-operator/v2/internal/controller"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type SuiteDbInstanace struct {
	Env      string
	Backend  string
	Host     string
	Port     uint16
	Username string
	Password string
	SSL      *kindav1.DbInstanceSSLConnection
}

func TestControllersDbInstancePostgres(t *testing.T) {
	t.Run("DbInstance Controller Postgres no SSL", func(t *testing.T) {
		instance := &SuiteDbInstanace{
			Backend:  "postgres",
			Env:      "postgres",
			Host:     test.GetPostgresHost(),
			Port:     test.GetPostgresPort(),
			Username: test.GetPostgresAdminUsername(),
			Password: test.GetPostgresAdminPassword(),
		}
		SuiteControllersDBInstance(t, instance)
	})
	t.Run("DbInstance Controller Postgres SSL", func(t *testing.T) {
		instance := &SuiteDbInstanace{
			Backend:  "postgres",
			Env:      "postgres_ssl",
			Host:     test.GetPostgresHost(),
			Port:     test.GetPostgresPort(),
			Username: test.GetPostgresAdminUsername(),
			Password: test.GetPostgresAdminPassword(),
			SSL: &kindav1.DbInstanceSSLConnection{
				Enabled:    true,
				SkipVerify: true,
			},
		}
		SuiteControllersDBInstance(t, instance)
	})
}

func TestControllersDbInstanceMariadb(t *testing.T) {
	t.Run("DbInstance Controller MySQL no SSL", func(t *testing.T) {
		instance := &SuiteDbInstanace{
			Backend:  "mysql",
			Env:      "mariadb",
			Host:     test.GetMysqlHost(),
			Port:     test.GetMysqlPort(),
			Username: "root",
			Password: test.GetMysqlAdminPassword(),
		}
		SuiteControllersDBInstance(t, instance)
	})

	t.Run("DbInstance Controller MySQL SSL", func(t *testing.T) {
		instance := &SuiteDbInstanace{
			Backend:  "mysql",
			Env:      "mariadb_ssl",
			Host:     test.GetMysqlHost(),
			Port:     test.GetMysqlPort(),
			Username: "root",
			Password: test.GetMysqlAdminPassword(),
			SSL: &kindav1.DbInstanceSSLConnection{
				Enabled:    true,
				SkipVerify: true,
			},
		}
		SuiteControllersDBInstance(t, instance)
	})
}

func TestControllersDbInstanceClickhouse(t *testing.T) {
	t.Run("DbInstance Controller Clickhouse no SSL", func(t *testing.T) {
		instance := &SuiteDbInstanace{
			Backend:  "clickhouse",
			Env:      "clickhouse",
			Host:     test.GetClickhouseHost(),
			Port:     test.GetClickhousePort(),
			Username: test.GetClickhouseAdminUser(),
			Password: test.GetClickhouseAdminPassword(),
		}
		SuiteControllersDBInstance(t, instance)
	})
}
// prepareSecret creates secret object for testing
func prepareSecret(name, namespace string, instance *SuiteDbInstanace) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"password": []byte(instance.Password),
			"username": []byte(instance.Username),
		},
	}
}

func prepareCM(name, namespace string, instance *SuiteDbInstanace) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Data: map[string]string{
			"host": instance.Host,
			"port": strconv.FormatUint(uint64(instance.Port), 10),
		},
	}
}

func prepareDbin(name, namespace string, instance *SuiteDbInstanace) *kindav1.DbInstance {
	dbin := &kindav1.DbInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: kindav1.DbInstanceSpec{
			Engine: &instance.Backend,
			Auth: &kindav1.DbInstanceAuth{
				Username: &kindav1.ValueSource{
					ValueFrom: &kindav1.ValueFrom{
						SecretKeyRef: &kindav1.SecretOrCMRef{
							Namespace: &namespace,
							Name:      &name,
							Key:       &[]string{"username"}[0],
						},
					},
				},
				Password: &kindav1.ValueSource{
					ValueFrom: &kindav1.ValueFrom{
						SecretKeyRef: &kindav1.SecretOrCMRef{
							Namespace: &namespace,
							Name:      &name,
							Key:       &[]string{"password"}[0],
						},
					},
				},
			},
			Endpoint: &kindav1.DbInstanceEndpoint{
				Host: &kindav1.ValueSource{
					ValueFrom: &kindav1.ValueFrom{
						ConfigMapKeyRef: &kindav1.SecretOrCMRef{
							Namespace: &namespace,
							Name:      &name,
							Key:       &[]string{"host"}[0],
						},
					},
				},
				Port: &kindav1.ValueSource{
					ValueFrom: &kindav1.ValueFrom{
						ConfigMapKeyRef: &kindav1.SecretOrCMRef{
							Namespace: &namespace,
							Name:      &name,
							Key:       &[]string{"port"}[0],
						},
					},
				},
			},
		},
	}
	if instance.SSL != nil {
		dbin.Spec.Endpoint.SSLConnection = instance.SSL
	}
	return dbin
}

func prepareNS(namespace string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: namespace,
		},
	}
}

func HelmfileApply(t *testing.T, env string) {
	t.Helper()

	cmd := exec.Command("task", "helmfile:apply", fmt.Sprintf("ENV=%s", env))
	if err := cmd.Run(); err != nil {
		t.Fatalf("failed to execute task: %v", err)
	}
}

func HelmfileDestroy(t *testing.T, env string) {
	t.Helper()

	cmd := exec.Command("task", "helmfile:destroy", fmt.Sprintf("ENV=%s", env))
	if err := cmd.Run(); err != nil {
		t.Fatalf("failed to execute task: %v", err)
	}
}

func SuiteControllersDBInstance(t *testing.T, instance *SuiteDbInstanace) {
	var env *testutils.EnvTest
	interval := time.Duration(5 * time.Second)
	ctrlCfg := &config.Config{
		DatabaseAwareness: true,
		ServerVersionTTL:  5 * time.Second,
	}
	var currentExpectedTTL time.Time
	var r func() *controller.DbInstanceReconciler

	t.Run("Prepare the environment", func(t *testing.T) {
		HelmfileApply(t, instance.Env)
		env = testutils.BootstrapTestEnv(t)
		r = func() *controller.DbInstanceReconciler {
			return &controller.DbInstanceReconciler{Client: env.Client, Interval: interval, Conf: ctrlCfg}
		}
	})

	t.Cleanup(func() {
		testutils.TearDownTestEnv(t, env)
		HelmfileDestroy(t, instance.Env)
	})

	t.Run("Non-existent resource", func(t *testing.T) {
		req := reconcile.Request{
			NamespacedName: types.NamespacedName{
				Name: "dummy",
			},
		}
		res, err := r().Reconcile(t.Context(), req)
		assert.NoError(GinkgoT(), err)
		assert.Equal(GinkgoT(), res, reconcile.Result{})
	})

	t.Run("Test a full reconciliation loop", func(t *testing.T) {
		namespace := "test-rec-loop"
		name := "test-rec-loop"
		req := reconcile.Request{
			NamespacedName: types.NamespacedName{
				Name: name,
			},
		}

		t.Run("Prepare resources", func(t *testing.T) {
			assert.NoError(t, env.Client.Create(t.Context(), prepareNS(name)))
			assert.NoError(t, env.Client.Create(t.Context(), prepareSecret(name, namespace, instance)))
			assert.NoError(t, env.Client.Create(t.Context(), prepareCM(name, namespace, instance)))
			assert.NoError(t, env.Client.Create(t.Context(), prepareDbin(name, namespace, instance)))
		})

		t.Run("Test a Successful reconciliation loop", func(t *testing.T) {
			res, err := r().Reconcile(t.Context(), req)
			// Getting a new dbinstance resource
			dbin := &kindav1.DbInstance{}
			assert.NoError(t, env.Client.Get(t.Context(), req.NamespacedName, dbin))

			assert.NoError(t, err)
			assert.Equal(t, instance.Backend, dbin.Status.Engine)

			assert.Equal(t, dbin.Status.OperatorVersion, commonhelper.OperatorVersion)
			assert.Equal(t, res, reconcile.Result{RequeueAfter: interval})
			assert.Equal(t, dbin.Status.MainEndpoint.Host, instance.Host)
			assert.Equal(t, dbin.Status.MainEndpoint.Port, instance.Port)
			if instance.SSL != nil {
				assert.Equal(t, dbin.Status.MainEndpoint.SSLConnection, *instance.SSL)
			}
			assert.True(t, dbin.Status.Ready)
			assert.Len(t, dbin.Status.WatchedResources, 2)

			currentExpectedTTL = time.Now().Add(ctrlCfg.ServerVersionTTL).Truncate(time.Second)
			assert.NotEmpty(t, dbin.Status.Version)
			assert.GreaterOrEqual(t, time.Second*2, currentExpectedTTL.Sub(time.Unix(dbin.Status.VersionTTL, 0)).Abs())
		})

		t.Run("Test the versionTTL logic", func(t *testing.T) {
			_, err := r().Reconcile(t.Context(), req)
			assert.NoError(t, err)
			dbin := &kindav1.DbInstance{}
			assert.NoError(t, env.Client.Get(t.Context(), req.NamespacedName, dbin))
			assert.GreaterOrEqual(t, time.Second*2, currentExpectedTTL.Sub(time.Unix(dbin.Status.VersionTTL, 0)).Abs())

			time.Sleep(ctrlCfg.ServerVersionTTL)
			_, err = r().Reconcile(t.Context(), req)
			assert.NoError(t, err)

			// After sleeping it should not equal old TTL anymore
			assert.NoError(t, env.Client.Get(t.Context(), req.NamespacedName, dbin))
			assert.LessOrEqual(t, time.Second*2, currentExpectedTTL.Sub(time.Unix(dbin.Status.VersionTTL, 0)).Abs())

			currentExpectedTTL = time.Now().Add(ctrlCfg.ServerVersionTTL).Truncate(time.Second)
			assert.GreaterOrEqual(t, time.Second*2, currentExpectedTTL.Sub(time.Unix(dbin.Status.VersionTTL, 0)).Abs())
		})
	})
}
