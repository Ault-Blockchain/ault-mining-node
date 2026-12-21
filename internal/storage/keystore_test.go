package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveLoadKeysRoundTrip(t *testing.T) {
	dir := t.TempDir()

	opKey, _, err := GenerateOperatorKey()
	require.NoError(t, err)
	vrfKey, _, err := GenerateVRFKey()
	require.NoError(t, err)

	keys := &StoredKeys{
		OperatorKeyHex: opKey,
		VRFKeyHex:      vrfKey,
		CreatedAt:      time.Unix(1_700_000_000, 0).UTC(),
	}

	require.NoError(t, SaveKeys(dir, keys))

	loaded, err := LoadKeys(dir)
	require.NoError(t, err)
	require.NotNil(t, loaded)

	assert.Equal(t, keys.OperatorKeyHex, loaded.OperatorKeyHex)
	assert.Equal(t, keys.VRFKeyHex, loaded.VRFKeyHex)
	assert.True(t, loaded.CreatedAt.Equal(keys.CreatedAt))
}

func TestLoadKeysMissingReturnsNil(t *testing.T) {
	dir := t.TempDir()

	keys, err := LoadKeys(dir)
	require.NoError(t, err)
	assert.Nil(t, keys)
}

func TestLoadKeysInvalidOperatorKey(t *testing.T) {
	dir := t.TempDir()

	vrfKey, _, err := GenerateVRFKey()
	require.NoError(t, err)

	payload, err := json.Marshal(&StoredKeys{
		OperatorKeyHex: "",
		VRFKeyHex:      vrfKey,
		CreatedAt:      time.Unix(1, 0).UTC(),
	})
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(KeysPath(dir), payload, 0o600))

	_, err = LoadKeys(dir)
	require.Error(t, err)
}

func TestWriteKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mining-agent.key")
	opKey, _, err := GenerateOperatorKey()
	require.NoError(t, err)

	require.NoError(t, WriteKeyFile(path, opKey))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, opKey, string(data))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	// An existing key is never overwritten.
	require.Error(t, WriteKeyFile(path, "00"))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, opKey, string(data))
}
