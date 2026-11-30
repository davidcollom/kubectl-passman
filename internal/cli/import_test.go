package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func useBackupTempDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}

	return dir
}

func TestBackupKubeconfigPrivateUniqueAndExactData(t *testing.T) {
	dir := useBackupTempDir(t)
	t.Setenv("TMPDIR", dir)
	source := filepath.Join(t.TempDir(), "config")
	data := []byte("token: secret\nclient-key-data: cHJpdmF0ZQ==\n\x00\xff")
	require.NoError(t, os.WriteFile(source, data, 0o600))

	var previous string

	for range 2 {
		path, err := backupKubeconfig(source)
		require.NoError(t, err)
		require.Equal(t, dir, filepath.Dir(path))
		require.NotEqual(t, previous, path, "rapid backups must have distinct names")

		previous = path
		info, err := os.Lstat(path)
		require.NoError(t, err)
		require.True(t, info.Mode().IsRegular())

		if runtime.GOOS != "windows" {
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}

		restored, err := os.ReadFile(filepath.Clean(path))
		require.NoError(t, err)
		require.Equal(t, data, restored, "backup must preserve exact kubeconfig bytes")
	}

	original, err := os.ReadFile(filepath.Clean(source))
	require.NoError(t, err)
	require.Equal(t, data, original)
}

func precreateBackupEntries(t *testing.T, dir, kind, target string, data []byte) []string {
	t.Helper()

	var entries []string

	now := time.Now()
	for offset := -60; offset <= 60; offset++ {
		timestamp := now.Add(time.Duration(offset) * time.Second).Format("20060102-150405")
		name := filepath.Join(dir, "kubeconfig-backup-"+timestamp)

		if kind == "symlink" {
			err := os.Symlink(target, name)
			if err != nil && runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable: %v", err)
			}

			require.NoError(t, err)
		} else {
			require.NoError(t, os.WriteFile(name, data, 0o600))
		}

		entries = append(entries, name)
	}

	return entries
}

func TestBackupKubeconfigDoesNotReusePreexistingEntries(t *testing.T) {
	dir := useBackupTempDir(t)
	t.Setenv("TMPDIR", dir)
	source := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(source, []byte("private kubeconfig"), 0o600))

	for _, kind := range []string{"file", "symlink"} {
		target := filepath.Join(t.TempDir(), "target")
		unchanged := []byte("must stay unchanged")
		require.NoError(t, os.WriteFile(target, unchanged, 0o600))

		attackDir := filepath.Join(dir, kind)
		require.NoError(t, os.Mkdir(attackDir, 0o700))
		t.Setenv("TMPDIR", attackDir)
		t.Setenv("TMP", attackDir)
		t.Setenv("TEMP", attackDir)
		entries := precreateBackupEntries(t, attackDir, kind, target, unchanged)
		path, err := backupKubeconfig(source)
		require.NoError(t, err)
		require.NotContains(t, entries, path, "backup must not reuse attacker-precreated entries")

		for _, name := range entries {
			actual, err := os.ReadFile(filepath.Clean(name))
			require.NoError(t, err)
			require.Equal(t, unchanged, actual, "preexisting entry must remain unchanged")
		}
	}
}

func TestBackupKubeconfigMissingSourceLeavesNoBackup(t *testing.T) {
	dir := useBackupTempDir(t)
	t.Setenv("TMPDIR", dir)
	path, err := backupKubeconfig(filepath.Join(t.TempDir(), "missing"))
	require.Error(t, err)
	require.Empty(t, path)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}
