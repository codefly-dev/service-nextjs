package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	runtimev1 "github.com/codefly-dev/core/generated/go/codefly/services/runtime/v1"
	"github.com/codefly-dev/core/resources"
	"github.com/codefly-dev/core/runners/dockerrun"
	"github.com/codefly-dev/core/runners/recoveryscope"
	"github.com/stretchr/testify/require"
)

// The fixture application: one dependency, linked from inside its own source
// (`file:leaf`), so a real `npm ci` installs it with no registry.
func dependencyPresenceApp(t *testing.T, root string) string {
	t.Helper()
	source := filepath.Join(root, "mod", "frontend", "code")
	copyTestdata(t, filepath.Join("testdata", "linked-package", "remote"), source)
	return source
}

// THE REGRESSION TEST. A node_modules directory that exists and is empty is
// what a freshly mounted dependency cache looks like, and what an install
// killed before it unpacked anything leaves behind. v0.0.171 read the
// directory's existence as "installed", skipped the install, and the service
// died on `sh: next: not found`.
func TestRuntimeInstallsIntoAnEmptyDependencyDirectory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	identity, environment := testIdentity(t, root)
	source := dependencyPresenceApp(t, root)
	require.NoError(t, os.MkdirAll(filepath.Join(source, "node_modules"), 0o755))

	runtime := initializedNativeRuntime(t, ctx, identity, environment)

	require.False(t, runtime.nodeDependenciesPresent(), "an empty directory is not an install")
	require.NoError(t, runtime.ensureNodeDependencies(ctx))
	require.FileExists(t, filepath.Join(source, "node_modules", "leaf", "package.json"),
		"the install ran")
	require.True(t, runtime.nodeDependenciesPresent())
}

// A completed install of the current lockfile is not repeated: `npm ci`
// removes node_modules before it installs, so a file left there survives only
// when no install ran. A warm start pays for reading two files.
func TestRuntimeDoesNotReinstallACompleteDependencyTree(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	identity, environment := testIdentity(t, root)
	source := dependencyPresenceApp(t, root)

	runtime := initializedNativeRuntime(t, ctx, identity, environment)
	require.NoError(t, runtime.ensureNodeDependencies(ctx))

	kept := filepath.Join(source, "node_modules", ".kept")
	require.NoError(t, os.WriteFile(kept, nil, 0o644))
	require.NoError(t, runtime.ensureNodeDependencies(ctx))
	require.FileExists(t, kept, "a complete tree is left alone")

	// The same tree stops being complete the moment the lockfile asks for
	// something it does not hold.
	require.NoError(t, os.WriteFile(filepath.Join(source, "package-lock.json"), []byte(`{
  "name": "remote", "version": "0.0.0", "lockfileVersion": 3, "requires": true,
  "packages": {
    "": {"name": "remote", "version": "0.0.0", "dependencies": {"leaf": "file:leaf", "twig": "file:leaf"}},
    "leaf": {"version": "0.0.0"},
    "node_modules/leaf": {"resolved": "leaf", "link": true},
    "node_modules/twig": {"resolved": "leaf", "link": true}
  }
}
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(source, "package.json"),
		[]byte(`{"name":"remote","version":"0.0.0","private":true,"dependencies":{"leaf":"file:leaf","twig":"file:leaf"}}`), 0o644))
	require.False(t, runtime.nodeDependenciesPresent(), "a tree installed for another lockfile is not this one's")
	require.NoError(t, runtime.ensureNodeDependencies(ctx))
	require.NoFileExists(t, kept, "the changed lockfile is installed")
	require.FileExists(t, filepath.Join(source, "node_modules", "twig", "package.json"))
}

// What decides, state by state, against the record npm itself writes last.
func TestNodeInstallCompleteReadsWhatNpmRecorded(t *testing.T) {
	const lock = `{"lockfileVersion": 3, "packages": {
		"": {"name": "app"},
		"node_modules/next": {"version": "16.4.6"},
		"node_modules/next/node_modules/nested": {"version": "1.0.0"},
		"node_modules/@next/swc-linux-arm64-musl": {"version": "16.4.6", "optional": true},
		"node_modules/@next/swc-darwin-arm64": {"version": "16.4.6", "optional": true}
	}}`
	const installedNext = `"node_modules/next": {"version": "16.4.6"}`
	const installedNested = `"node_modules/next/node_modules/nested": {"version": "1.0.0"}`
	for _, state := range []struct {
		name     string
		recorded string // node_modules/.package-lock.json; "" for none
		want     bool
	}{
		{"an empty directory", "", false},
		{"a record that is not one", `{"packages": `, false},
		{"a package missing", `{"packages": {` + installedNext + `}}`, false},
		{"another version installed", `{"packages": {"node_modules/next": {"version": "16.3.6"}, ` + installedNested + `}}`, false},
		{"complete, with only this platform's optional package",
			`{"packages": {` + installedNext + `, ` + installedNested + `, "node_modules/@next/swc-linux-arm64-musl": {"version": "16.4.6", "optional": true}}}`, true},
		{"complete, with no optional package", `{"packages": {` + installedNext + `, ` + installedNested + `}}`, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			dir := t.TempDir()
			modules := filepath.Join(dir, "node_modules")
			require.NoError(t, os.MkdirAll(filepath.Join(modules, "next"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"app"}`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte(lock), 0o644))
			if state.recorded != "" {
				require.NoError(t, os.WriteFile(filepath.Join(modules, ".package-lock.json"), []byte(state.recorded), 0o644))
			}
			require.Equal(t, state.want, nodeInstallComplete(dir, modules))
		})
	}

	t.Run("unpinned, declared packages decide", func(t *testing.T) {
		dir := t.TempDir()
		modules := filepath.Join(dir, "node_modules")
		require.NoError(t, os.MkdirAll(modules, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "package.json"),
			[]byte(`{"name":"app","dependencies":{"next":"^16"},"devDependencies":{"vitest":"^3"}}`), 0o644))
		require.False(t, nodeInstallComplete(dir, modules))
		require.NoError(t, os.WriteFile(filepath.Join(modules, ".package-lock.json"),
			[]byte(`{"packages": {"node_modules/next": {"version": "16.4.6"}}}`), 0o644))
		require.False(t, nodeInstallComplete(dir, modules), "vitest is declared and absent")
		require.NoError(t, os.WriteFile(filepath.Join(modules, ".package-lock.json"),
			[]byte(`{"packages": {"node_modules/next": {"version": "16.4.6"}, "node_modules/vitest": {"version": "3.0.0"}}}`), 0o644))
		require.True(t, nodeInstallComplete(dir, modules))
	})

	t.Run("nothing required, nothing to install", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"app"}`), 0o644))
		require.True(t, nodeInstallComplete(dir, filepath.Join(dir, "node_modules")))
	})
}

// The defect where it happened: a container run mounts a per-scope cache over
// node_modules, core creates that cache empty, and the host's own tree beside
// it is complete. The first start must install into the cache; the second
// must find it complete and install nothing.
//
// A skip is not a pass: without a Docker engine this proves nothing, and the
// two tests above are then the only cover.
func TestContainerRunInstallsIntoItsFreshDependencyCache(t *testing.T) {
	ctx := context.Background()
	if !dockerrun.DockerEngineRunning(ctx) {
		t.Skip("no Docker engine: the container dependency cache is not exercised")
	}
	t.Setenv(resources.CodeflyHomeEnv, t.TempDir())
	// Under `codefly agent ci` this test binary is itself a service process
	// and inherits the run's container recovery marker, which names the run's
	// launcher, not this test's parent; core refuses to create a container on
	// it. This runtime is the test's own and is destroyed by the test.
	t.Setenv(recoveryscope.EnvironmentVariable, "")
	// Resolved, because the container mounts the service directory as it is
	// spelled and works from the source directory as it resolves: under a
	// symlinked temporary directory (macOS) the two name different paths.
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	identity, environment := testIdentity(t, root)
	source := dependencyPresenceApp(t, root)
	// The host's tree is installed and complete, and is not the container's.
	host := initializedNativeRuntime(t, ctx, identity, environment)
	require.NoError(t, host.ensureNodeDependencies(ctx))
	require.True(t, host.nodeDependenciesPresent())

	runtime := NewRuntime(NewService())
	env, err := environment.Proto()
	require.NoError(t, err)
	_, err = runtime.Load(ctx, &runtimev1.LoadRequest{Identity: identity, Environment: env, DisableCatch: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := runtime.Destroy(ctx, &runtimev1.DestroyRequest{})
		require.NoError(t, err)
	})
	ready, err := runtime.Init(ctx, &runtimev1.InitRequest{RuntimeContext: resources.NewRuntimeContextContainer()})
	require.NoError(t, err)
	require.Equal(t, runtimev1.InitStatus_READY, ready.GetStatus().GetState(), ready.GetStatus().GetMessage())

	// The container runs as the invoking user, who has no home in the image;
	// npm fails any install that fetches a package without a writable one.
	home, err := runtime.runnerEnvironment.NewProcess("sh", "-c", `test "$HOME" = "$1" && test -w "$HOME"`, "sh", containerHome)
	require.NoError(t, err)
	require.NoError(t, home.Run(ctx), "the container user has a writable home")

	cache := runtime.installedModulesDir
	require.NotEmpty(t, cache, "a container run names the cache it mounts")
	require.NotEqual(t, filepath.Join(source, "node_modules"), cache)
	entries, err := os.ReadDir(cache)
	require.NoError(t, err, "core creates the cache before anything is installed")
	require.Empty(t, entries)
	require.False(t, runtime.nodeDependenciesPresent(), "an empty mounted cache is not an install")

	require.NoError(t, runtime.ensureNodeDependencies(ctx))
	require.FileExists(t, filepath.Join(cache, ".package-lock.json"), "npm installed into the cache")
	require.True(t, runtime.nodeDependenciesPresent())

	kept := filepath.Join(cache, ".kept")
	require.NoError(t, os.WriteFile(kept, nil, 0o644))
	require.NoError(t, runtime.ensureNodeDependencies(ctx))
	require.FileExists(t, kept, "a complete cache is not reinstalled")
}
