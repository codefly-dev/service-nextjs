package main

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/codefly-dev/core/agents"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
	owner := &localStageOwner{}
	t.Cleanup(func() { require.NoError(t, owner.release()) })
	_, _, err := owner.stage(ctx, service, project)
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
		owner := &localStageOwner{}
		t.Cleanup(func() { require.NoError(t, owner.release()) })
		_, _, err := owner.stage(t.Context(), dir, filepath.Join(dir, "code"))
		require.ErrorContains(t, err, "expected one local source for @codefly-dev/missing, found 0")
	})
	t.Run("failed local package is reported by the invoking CLI", func(t *testing.T) {
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\necho 'npm error code ENOTFOUND' >&2\necho 'registry URL contains SECRET-SENTINEL' >&2\nexit 1\n"), 0700))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		capture := &stageLogCapture{}
		ctx := wool.New(t.Context(), &wool.Resource{Kind: "service", Unique: "app/frontend"}).WithLogger(capture).Inject(t.Context())
		owner := &localStageOwner{}
		t.Cleanup(func() { require.NoError(t, owner.release()) })
		_, _, err := owner.stage(ctx, dir, filepath.Join(dir, "code"))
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
	runtimeEnv, err := env.Proto()
	require.NoError(t, err)
	for _, failStart := range []bool{false, true} {
		name := "terminal stop after restart"
		if failStart {
			name = "terminal stop after failed startup"
		}
		t.Run(name, func(t *testing.T) {
			client, lifetime, exit := startLocalSourceAgent(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			ctx = metadata.AppendToOutgoingContext(ctx, agents.AuthMetadataKey, "test-local-agent")
			loaded, err := client.Load(ctx, &runtimev1.LoadRequest{Identity: id, Environment: runtimeEnv, DisableCatch: true})
			require.NoError(t, err)
			require.Equal(t, runtimev1.LoadStatus_READY, loaded.GetStatus().GetState(), "%v", loaded)
			kind := resources.NewRuntimeContextNative()
			mappings, err := ports.GenerateNetworkMappings(ctx, env, ws, resources.ServiceIdentityFromProto(id), loaded.GetEndpoints(), kind)
			require.NoError(t, err)
			initialized, err := client.Init(ctx, &runtimev1.InitRequest{RuntimeContext: kind, ProposedNetworkMappings: mappings})
			require.NoError(t, err)
			require.Equal(t, runtimev1.InitStatus_READY, initialized.GetStatus().GetState(), "%v", initialized)
			// Fail after the full dependency stage was created, as in a real
			// startup failure: the module fixture directory is absent.
			fixtures := filepath.Join(filepath.Dir(dir), "fixtures")
			if failStart {
				moved := fixtures + "-moved"
				require.NoError(t, os.Rename(fixtures, moved))
				t.Cleanup(func() { require.NoError(t, os.Rename(moved, fixtures)) })
			}
			start, err := client.Start(ctx, &runtimev1.StartRequest{})
			require.NoError(t, err)
			if failStart {
				require.Equal(t, runtimev1.StartStatus_ERROR, start.GetStatus().GetState(), "%v", start)
			} else {
				require.Equal(t, runtimev1.StartStatus_STARTED, start.GetStatus().GetState(), "%v", start)
				httpEndpoint, err := resources.FindHTTPEndpoint(ctx, loaded.GetEndpoints())
				require.NoError(t, err)
				net, err := resources.FindNetworkInstanceInNetworkMappings(ctx, mappings, httpEndpoint, resources.NewNativeNetworkAccess())
				require.NoError(t, err)
				checkPage := func(path, expected string) {
					t.Helper()
					res, err := http.Get(strings.TrimRight(net.Address, "/") + path)
					require.NoError(t, err)
					defer func() { _ = res.Body.Close() }()
					body, err := io.ReadAll(res.Body)
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, res.StatusCode)
					require.Contains(t, string(body), expected)
				}
				checkPage("/", "edited local Next kit")
				stopped, err := client.Stop(ctx, &runtimev1.StopRequest{})
				require.NoError(t, err)
				require.Equal(t, runtimev1.StopStatus_SUCCESS, stopped.GetStatus().GetState())
				restart, err := client.Start(ctx, &runtimev1.StartRequest{})
				require.NoError(t, err)
				require.Equal(t, runtimev1.StartStatus_STARTED, restart.GetStatus().GetState(), "%v", restart)
				checkPage("/api/fixtures", "module fixture")
			}
			stopped, err := client.Stop(ctx, &runtimev1.StopRequest{})
			require.NoError(t, err)
			require.Equal(t, runtimev1.StopStatus_SUCCESS, stopped.GetStatus().GetState())
			var stages []string
			require.NoError(t, filepath.WalkDir(lifetime, func(path string, d os.DirEntry, err error) error {
				if err == nil && d.IsDir() && strings.HasPrefix(d.Name(), "codefly-nextjs-") {
					stages = append(stages, path)
				}
				return err
			}))
			require.Len(t, stages, 1, "ordinary Stop keeps the isolated app ready for a restart")
			exit() // The CLI closes the agent after Stop; it sends no Destroy.
			require.NoDirExists(t, stages[0])
			entries, err := filepath.Glob(filepath.Join(lifetime, "codefly-next-runtime-*"))
			require.NoError(t, err)
			require.Empty(t, entries, "the terminal agent releases its installer scratch too")
		})
	}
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

// Re-execute the test binary as the real agent entry point. A private TMPDIR
// makes leaked stages measurable without inspecting other active runs.
func startLocalSourceAgent(t *testing.T) (runtimev1.RuntimeClient, string, func()) {
	t.Helper()
	lifetime, err := os.MkdirTemp("", "next-lifecycle-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(lifetime)) })
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNextAgentEntrypoint$")
	cmd.Env = append(os.Environ(), "CODEFLY_TEST_AGENT_PROCESS=1", "CODEFLY_AGENT_TOKEN=test-local-agent", "CODEFLY_AGENT_UDS_PATH=", "TMPDIR="+lifetime)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	reader := bufio.NewReader(out)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	_, address, ok := strings.Cut(strings.TrimSpace(line), "|")
	require.True(t, ok, line)
	go func() { _, _ = io.Copy(io.Discard, reader) }()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return runtimev1.NewRuntimeClient(conn), lifetime, func() { require.NoError(t, cmd.Process.Signal(syscall.SIGTERM)); require.NoError(t, cmd.Wait()) }
}

func TestNextAgentEntrypoint(t *testing.T) {
	if os.Getenv("CODEFLY_TEST_AGENT_PROCESS") != "1" {
		t.Skip("child agent entry point")
	}
	main()
}

func TestDestroyReleasesLocalSourceOwnerBeforeProcessExit(t *testing.T) {
	rt := NewRuntime(NewService())
	original, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	rt.localSourceOriginal = original
	rt.sourceStages.root = filepath.Join(t.TempDir(), "owner")
	scratch := filepath.Join(rt.sourceStages.root, "stage")
	require.NoError(t, os.MkdirAll(scratch, 0700))
	rt.localSourceStage = scratch
	rt.setSourceLocation(scratch)
	for range 2 {
		response, err := rt.Destroy(t.Context(), &runtimev1.DestroyRequest{})
		require.NoError(t, err)
		require.Equal(t, runtimev1.DestroyStatus_SUCCESS, response.GetStatus().GetState())
	}
	require.NoDirExists(t, filepath.Dir(scratch))
	require.DirExists(t, original)
	require.Equal(t, original, rt.sourceLocation)
}
