package deployments

import (
	"archive/tar"
	"io"
	"testing"

	portainer "github.com/portainer/portainer/api"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecretValue = "vault-resolved-secret"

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
		cmd, input, err := (&stackDeployer{}).buildUnpackerCmdForStack(stack, operation, testKeepFilesOptions())
		require.NoError(t, err)

		for _, arg := range cmd {
			assert.NotContains(t, arg, testSecretValue, operation)
			assert.NotContains(t, arg, "--env", operation)
		}
		assert.Contains(t, cmd, "--input-file="+unpackerInputPath, operation)

		var decoded unpackerInput
		require.NoError(t, json.Unmarshal(input, &decoded))
		assert.Equal(t, []string{"DB_PASSWORD=" + testSecretValue, "MULTILINE=line1\nline2"}, decoded.Env, operation)
	}
}

func TestBuildUnpackerCmdWithoutEnvHasNoInput(t *testing.T) {
	t.Parallel()

	cmd, input, err := (&stackDeployer{}).buildUnpackerCmdForStack(testRemoteStack(), OperationDeploy, testKeepFilesOptions())
	require.NoError(t, err)
	assert.Nil(t, input)
	for _, arg := range cmd {
		assert.NotContains(t, arg, "--input-file")
	}
}

func TestUnpackerInputArchive(t *testing.T) {
	t.Parallel()

	input := []byte(`{"env":["DB_PASSWORD=` + testSecretValue + `"]}`)
	archive, err := unpackerInputArchive(input)
	require.NoError(t, err)

	tr := tar.NewReader(archive)

	dir, err := tr.Next()
	require.NoError(t, err)
	assert.Equal(t, "vessel-unpacker/", dir.Name)
	assert.Equal(t, int64(0o700), dir.Mode)

	file, err := tr.Next()
	require.NoError(t, err)
	assert.Equal(t, unpackerInputPath, "/"+file.Name)
	assert.Equal(t, int64(0o600), file.Mode)

	content, err := io.ReadAll(tr)
	require.NoError(t, err)
	assert.Equal(t, input, content)

	_, err = tr.Next()
	assert.ErrorIs(t, err, io.EOF)
}
