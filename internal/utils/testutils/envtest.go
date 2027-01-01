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
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
	"k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	kindarocksv1beta1 "github.com/db-operator/db-operator/v2/api/v1beta1"
	corev1 "k8s.io/api/core/v1"
)

// EnvTest holds entities required for k8s env testing
type EnvTest struct {
	Config  *rest.Config
	Client  client.Client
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

// BootstrapTestEnv starts a k8s env test environment and stops it when the test is finished
func BootstrapTestEnv(t *testing.T) *EnvTest {
	t.Helper()
	env := EnvTest{}

	k8sBin, err := LatestK8sAssetsDir(filepath.Join("..", "..", "bin", "k8s"))
	require.NoError(t, err)

	env.TestEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		BinaryAssetsDirectory: k8sBin,
	}

	env.Config, err = env.TestEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, env.TestEnv.Stop())
	})

	require.NoError(t, corev1.AddToScheme(scheme.Scheme))
	require.NoError(t, kindarocksv1beta1.AddToScheme(scheme.Scheme))
	require.NoError(t, kindav1.AddToScheme(scheme.Scheme))

	//+kubebuilder:scaffold:scheme

	env.Client, err = client.New(env.Config, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)
	return &env
}
