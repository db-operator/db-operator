package testutils

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"golang.org/x/mod/semver"
	"k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	corev1 "k8s.io/api/core/v1"
	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	kindarocksv1beta1 "github.com/db-operator/db-operator/v2/api/v1beta1"
)

// EnvTest holds entities required for k8s env testing
type EnvTest struct {
	Config *rest.Config
	Client client.Client
	TestEnv *envtest.Environment
}

func LatestK8sAssetsDir(baseDir string) (string, error) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return "", err
	}

	suffix := fmt.Sprintf("-%s-%s", runtime.GOOS, runtime.GOARCH)

	var versions []string
	versionToDir := make(map[string]string)

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		name := e.Name()
		if !strings.HasSuffix(name, suffix) {
			continue
		}

		ver := strings.TrimSuffix(name, suffix)
		semVer := "v" + ver
		if !semver.IsValid(semVer) {
			continue
		}

		versions = append(versions, semVer)
		versionToDir[semVer] = filepath.Join(baseDir, name)
	}

	if len(versions) == 0 {
		return "", fmt.Errorf("no Kubernetes assets found in %s", baseDir)
	}

	sort.Slice(versions, func(i, j int) bool {
		return semver.Compare(versions[i], versions[j]) > 0
	})

	return versionToDir[versions[0]], nil
}

// BootstrapTestEnv starts a k8s env test environment
func BootstrapTestEnv(t *testing.T) *EnvTest {
	env := EnvTest{}

	var err error
	k8sBin, err := LatestK8sAssetsDir(filepath.Join("..", "..", "bin", "k8s"))
	assert.NoError(t, err)

	env.TestEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		BinaryAssetsDirectory: k8sBin,
	}

	env.Config, err = env.TestEnv.Start()
	assert.NoError(t, err)
	assert.NotNil(t, env.Config)

	err = corev1.AddToScheme(scheme.Scheme)
	assert.NoError(t, err)

	err = kindarocksv1beta1.AddToScheme(scheme.Scheme)
	assert.NoError(t, err)

	err = kindav1.AddToScheme(scheme.Scheme)
	assert.NoError(t, err)

	//+kubebuilder:scaffold:scheme

	env.Client, err = client.New(env.Config, client.Options{Scheme: scheme.Scheme})
	assert.NoError(t, err)
	assert.NotNil(t, env.Client)
	return &env
}

// TearDownTestEnv stops the k8s env test environment
func TearDownTestEnv(t *testing.T, env *EnvTest) {
	err := env.TestEnv.Stop()
	assert.NoError(t, err)
}
