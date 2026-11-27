package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/codefly-dev/core/resources"
	"github.com/stretchr/testify/require"
)

func TestSelectedModuleDirectoriesLocateFixturesFromOriginalProject(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	project := filepath.Join(root, "services", "frontend", "code")
	require.NoError(t, os.MkdirAll(project, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "module.codefly.yaml"), []byte("kind: module\nname: example\n"), 0600))
	fixtures := filepath.Join(root, "fixtures")
	require.NoError(t, os.Mkdir(fixtures, 0700))
	declared := map[string]string{"FIXTURES_DIR": "fixtures"}
	variables, err := selectedModuleDirectories(t.Context(), project, declared, nil)
	require.NoError(t, err)
	require.Equal(t, []*resources.EnvironmentVariable{resources.Env("FIXTURES_DIR", fixtures)}, variables)
	variables, err = selectedModuleDirectories(t.Context(), project, declared, []*resources.EnvironmentVariable{resources.Env("FIXTURES_DIR", "/mounted")})
	require.NoError(t, err)
	require.Empty(t, variables)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, "escape")))
	for _, path := range []string{"../other", "escape", "missing", "module.codefly.yaml"} {
		_, err = selectedModuleDirectories(t.Context(), project, map[string]string{"FIXTURES_DIR": path}, nil)
		require.Error(t, err, path)
	}
}
