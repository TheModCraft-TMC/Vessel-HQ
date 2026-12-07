package deployments

import (
	"archive/tar"
	"io"
	"path"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testSecretValue = "vault-resolved-secret"
	testInputPath   = "/vessel-unpacker-input-test/input.json"
)

func testInputOptions() unpackerCmdBuilderOptions {
	opts := testKeepFilesOptions()
	opts.inputFile = testInputPath

	return opts
}

func TestBuildUnpackerCmdKeepsEnvValuesOffTheCommandLine(t *testing.T) {
	t.Parallel()

	stack := testRemoteStack()
	stack.Env = []portainer.Pair{
		{Name: "DB_PASSWORD", Value: testSecretValue},
		{Name: "MULTILINE", Value: "line1\nline2"},
		{Name: "", Value: "ignored"},
		{Name: "  ", Value: "ignored"},
	}

	for _, operation := range []StackRemoteOperation{OperationDeploy, OperationComposeStart, OperationSwarmDeploy, OperationSwarmStart} {
		cmd, input, err := (&stackDeployer{}).buildUnpackerCmdForStack(stack, operation, testInputOptions())
		require.NoError(t, err)

		for _, arg := range cmd {
			assert.NotContains(t, arg, testSecretValue, operation)
			assert.NotContains(t, arg, "--env", operation)
		}
		assert.Contains(t, cmd, "--input-file="+testInputPath, operation)

		var decoded unpackerInput
		require.NoError(t, json.Unmarshal(input, &decoded))
		assert.Equal(t, []string{"DB_PASSWORD=" + testSecretValue, "MULTILINE=line1\nline2"}, decoded.Env, operation)
	}
}

func TestBuildUnpackerCmdWithoutEnvHasNoInput(t *testing.T) {
	t.Parallel()

	cmd, input, err := (&stackDeployer{}).buildUnpackerCmdForStack(testRemoteStack(), OperationDeploy, testInputOptions())
	require.NoError(t, err)
	assert.Nil(t, input)
	for _, arg := range cmd {
		assert.NotContains(t, arg, "--input-file")
	}
}

func TestUnpackerInputArchive(t *testing.T) {
	t.Parallel()

	input := []byte(`{"env":["DB_PASSWORD=` + testSecretValue + `"]}`)
	archive, err := unpackerInputArchive(testInputPath, input)
	require.NoError(t, err)

	tr := tar.NewReader(archive)

	dir, err := tr.Next()
	require.NoError(t, err)
	assert.Equal(t, "vessel-unpacker-input-test/", dir.Name)
	assert.Equal(t, int64(0o700), dir.Mode)

	file, err := tr.Next()
	require.NoError(t, err)
	assert.Equal(t, testInputPath, "/"+file.Name)
	assert.Equal(t, int64(0o600), file.Mode)

	content, err := io.ReadAll(tr)
	require.NoError(t, err)
	assert.Equal(t, input, content)

	_, err = tr.Next()
	assert.ErrorIs(t, err, io.EOF)
}

func TestBuildUnpackerCmdRequiresAnInputPath(t *testing.T) {
	t.Parallel()

	stack := testRemoteStack()
	stack.Env = []portainer.Pair{{Name: "DB_PASSWORD", Value: testSecretValue}}

	_, _, err := (&stackDeployer{}).buildUnpackerCmdForStack(stack, OperationDeploy, testKeepFilesOptions())
	require.Error(t, err)
}

func TestNewUnpackerInputPathAvoidsBindMounts(t *testing.T) {
	t.Parallel()

	first, err := newUnpackerInputPath([]string{"/mnt/stack", "/var/run/docker.sock"})
	require.NoError(t, err)
	second, err := newUnpackerInputPath(nil)
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(first, unpackerInputDirPrefix), first)
	assert.True(t, strings.HasSuffix(first, "/"+unpackerInputFileName), first)
	assert.NotEqual(t, first, second, "the directory name is random")

	_, err = newUnpackerInputPath([]string{"/mnt/stack", "/"})
	require.Error(t, err, "a bind mount of / covers every path")

	dir := path.Dir(first)
	for _, target := range []string{"/", "//", " / ", dir, dir + "/"} {
		require.Error(t, checkUnpackerInputDir(dir, []string{"/mnt/stack", target}), target)
	}

	for _, target := range []string{"/mnt/stack", "/var/run/docker.sock", dir + "-other", dir + "/child"} {
		require.NoError(t, checkUnpackerInputDir(dir, []string{target}), target)
	}
}
