package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	basev1 "github.com/codefly-dev/core/generated/go/codefly/base/v1"
	runtimev1 "github.com/codefly-dev/core/generated/go/codefly/services/runtime/v1"
	"github.com/codefly-dev/core/network"
	"github.com/codefly-dev/core/resources"
	"github.com/codefly-dev/core/wool"
	"github.com/stretchr/testify/require"
)

type stageLogCapture struct{ lines []string }

func (c *stageLogCapture) Process(entry *wool.Log) { c.lines = append(c.lines, entry.String()) }

func TestLocalSourceStageUsesTheInvokingCLIAndCleansFailedStages(t *testing.T) {
	service := t.TempDir()
	project := filepath.Join(service, "code")
	require.NoError(t, os.Mkdir(project, 0700))
	script := filepath.Join(t.TempDir(), "codefly")
	log := filepath.Join(t.TempDir(), "cwd")
	t.Setenv("TEST_STAGE_CWD", log)
	t.Setenv("CODEFLY_LOCAL_SOURCE_ROOT", service)
	t.Setenv("CODEFLY_LOCAL_SOURCE_BRANCH", "topic")
	t.Setenv("CODEFLY_BINARY", script)
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = local-npm-service ] || exit 2\npwd > \"$TEST_STAGE_CWD\"\necho 'npm error code ENOTFOUND' >&2\necho 'registry URL contains SECRET-SENTINEL' >&2\necho 'codefly: local npm package failed: @example/kit' >&2\nexit 7\n"), 0700))
	capture := &stageLogCapture{}
	ctx := wool.New(t.Context(), &wool.Resource{Kind: "service", Unique: "saas/frontend"}).WithLogger(capture).Inject(t.Context())
	_, _, err := stageLocalNodeService(ctx, service, project)
	require.ErrorContains(t, err, "exit status 7")
	require.ErrorContains(t, err, "@example/kit")
	require.ErrorContains(t, err, "ENOTFOUND")
	require.NotContains(t, err.Error(), "SECRET-SENTINEL")
	logs := strings.Join(capture.lines, "\n")
	require.Contains(t, logs, "@example/kit")
	require.Contains(t, logs, "ENOTFOUND")
	require.NotContains(t, logs, "SECRET-SENTINEL")
	cwd, err := os.ReadFile(log)
	require.NoError(t, err)
	require.NoDirExists(t, strings.TrimSpace(string(cwd)))
	require.NoDirExists(t, filepath.Join(project, "node_modules"))
}

func TestNativeNextServesEditedSourcePackage(t *testing.T) {
	binary := os.Getenv("CODEFLY_SOURCE_TEST_BINARY")
	if binary == "" {
		t.Skip("set CODEFLY_SOURCE_TEST_BINARY to a CLI with local source support")
	}
	ctx := t.Context()
	collection := t.TempDir()
	serviceRepo := filepath.Join(collection, "app")
	kit := filepath.Join(collection, "kit")
	require.NoError(t, os.MkdirAll(serviceRepo, 0700))
	require.NoError(t, os.Mkdir(kit, 0700))
	id, env := testIdentity(t, serviceRepo)
	dir := filepath.Join(serviceRepo, id.RelativeToWorkspace)
	writeProductionTestFile(t, dir, "service.codefly.yaml", "name: frontend\nversion: 0.0.0\nendpoints:\n  - {name: http, api: http}\nspec:\n  local-module-directories:\n    FIXTURES_DIR: fixtures\n")
	writeProductionTestFile(t, filepath.Dir(dir), "fixtures/local.txt", "module fixture")
	base, err := readNodePackageManifest("base/code")
	require.NoError(t, err)
	deps := map[string]string{"@codefly-dev/local-next-kit": "file:missing-published.tgz"}
	for _, n := range []string{"next", "react", "react-dom"} {
		deps[n] = base.Dependencies[n]
	}
	pkg, err := json.Marshal(map[string]any{"name": "local-next-app", "version": "1.0.0", "scripts": map[string]string{"dev": "next dev --webpack"}, "dependencies": deps})
	require.NoError(t, err)
	writeProductionTestFile(t, dir, "code/package.json", string(pkg))
	writeProductionTestFile(t, dir, "code/pages/index.js", "import message from '@codefly-dev/local-next-kit'; export default function Page(){return message}")
	writeProductionTestFile(t, dir, "code/pages/api/fixtures.js", `import fs from 'node:fs';import path from 'node:path';export default function fixtures(_req,res){res.send(fs.readFileSync(path.join(process.env.FIXTURES_DIR,'local.txt'),'utf8'))}`)
	writeProductionTestFile(t, dir, "code/next.config.mjs", "export default {transpilePackages: ['@codefly-dev/local-next-kit']}")
	writeProductionTestFile(t, kit, "style.css", "body { color: navy; }")
	writeProductionTestFile(t, kit, "package.json", `{"name":"@codefly-dev/local-next-kit","version":"2.0.0","main":"index.js","peerDependencies":{"react":"*"}}`)
	writeProductionTestFile(t, kit, "index.js", "module.exports='old value'")
	for _, repo := range []string{serviceRepo, kit} {
		for _, args := range [][]string{{"init", "-b", "topic"}, {"remote", "add", "origin", "https://github.com/codefly-dev/" + filepath.Base(repo) + ".git"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "fixture"}} {
			out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
			require.NoError(t, err, string(out))
		}
	}
	writeProductionTestFile(t, kit, "index.js", "import './style.css'; import {version} from 'react'; export default 'edited local Next kit ' + version")
	t.Setenv("CODEFLY_BINARY", binary)
	t.Setenv("CODEFLY_LOCAL_SOURCE_ROOT", collection)
	t.Setenv("CODEFLY_LOCAL_SOURCE_BRANCH", "topic")
	t.Setenv(resources.CodeflyHomeEnv, t.TempDir())
	t.Run("missing local checkout is named before npm runs", func(t *testing.T) {
		manifest := filepath.Join(dir, "code", "package.json")
		t.Cleanup(func() { require.NoError(t, os.WriteFile(manifest, pkg, 0600)) })
		require.NoError(t, os.WriteFile(manifest, []byte(`{"name":"app","dependencies":{"@codefly-dev/missing":"1.0.0"}}`), 0600))
		_, _, err := stageLocalNodeService(t.Context(), dir, filepath.Join(dir, "code"))
		require.ErrorContains(t, err, "expected one local source for @codefly-dev/missing, found 0")
	})
	t.Run("failed local package is reported by the invoking CLI", func(t *testing.T) {
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\necho 'npm error code ENOTFOUND' >&2\necho 'registry URL contains SECRET-SENTINEL' >&2\nexit 1\n"), 0700))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		capture := &stageLogCapture{}
		ctx := wool.New(t.Context(), &wool.Resource{Kind: "service", Unique: "app/frontend"}).WithLogger(capture).Inject(t.Context())
		_, _, err := stageLocalNodeService(ctx, dir, filepath.Join(dir, "code"))
		require.ErrorContains(t, err, "@codefly-dev/local-next-kit")
		logs := strings.Join(capture.lines, "\n")
		require.Contains(t, logs, "@codefly-dev/local-next-kit")
		require.Contains(t, logs, "ENOTFOUND")
		require.NotContains(t, logs, "SECRET-SENTINEL")
	})

	ws, err := resources.LoadWorkspaceFromDir(ctx, serviceRepo)
	require.NoError(t, err)
	ports, err := network.NewRuntimeManager(ctx, nil)
	require.NoError(t, err)
	ports.WithTemporaryPorts()
	rt := NewRuntime(NewService())
	runtimeEnv, err := env.Proto()
	require.NoError(t, err)
	loaded, err := rt.Load(ctx, &runtimev1.LoadRequest{Identity: id, Environment: runtimeEnv, DisableCatch: true})
	require.NoError(t, err)
	require.Equal(t, runtimev1.LoadStatus_READY, loaded.GetStatus().GetState(), "%v", loaded)
	kind := resources.NewRuntimeContextNative()
	maps, err := ports.GenerateNetworkMappings(ctx, env, ws, rt.Identity, rt.Endpoints, kind)
	require.NoError(t, err)
	initialized, err := rt.Init(ctx, &runtimev1.InitRequest{RuntimeContext: kind, ProposedNetworkMappings: maps})
	require.NoError(t, err)
	require.Equal(t, runtimev1.InitStatus_READY, initialized.GetStatus().GetState(), "%v", initialized)
	staged := rt.localSourceStage
	t.Cleanup(func() {
		_, _ = rt.Stop(context.Background(), &runtimev1.StopRequest{})
		_, _ = rt.Destroy(context.Background(), &runtimev1.DestroyRequest{})
		require.NoDirExists(t, staged)
	})
	start, err := rt.Start(ctx, &runtimev1.StartRequest{})
	require.NoError(t, err)
	require.Equal(t, runtimev1.StartStatus_STARTED, start.GetStatus().GetState(), "%v", start)
	endpoint, err := resources.FindNetworkInstanceInNetworkMappings(ctx, maps, rt.HttpEndpoint, resources.NewNativeNetworkAccess())
	require.NoError(t, err)
	res, err := http.Get(endpoint.Address)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, string(body), "edited local Next kit")
	fixtureRes, err := http.Get(strings.TrimRight(endpoint.Address, "/") + "/api/fixtures")
	require.NoError(t, err)
	defer func() { _ = fixtureRes.Body.Close() }()
	fixture, err := io.ReadAll(fixtureRes.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, fixtureRes.StatusCode)
	require.Equal(t, "module fixture", string(fixture))
	require.NoDirExists(t, filepath.Join(dir, "code", "node_modules"))
}

func TestSelectedNodeSourcesRefuseUnsupportedRunners(t *testing.T) {
	t.Setenv("CODEFLY_LOCAL_SOURCE_BRANCH", "topic")
	for _, kind := range []*basev1.RuntimeContext{resources.NewRuntimeContextContainer(), resources.NewRuntimeContextNix()} {
		t.Run(kind.Kind, func(t *testing.T) {
			rt := NewRuntime(NewService())
			rt.Runtime.RuntimeContext = kind
			rt.setSourceLocation(t.TempDir())
			err := rt.CreateRunnerEnvironment(t.Context())
			require.ErrorContains(t, err, rt.sourceLocation)
			require.ErrorContains(t, err, "requires the native Next.js runner")
			require.Nil(t, rt.runnerEnvironment)
		})
	}
}
