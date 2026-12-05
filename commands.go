package main

import (
	"bytes"
	"context"
	"fmt"
	"github.com/codefly-dev/core/readiness"
	"net/http"
	"strings"
	"time"

	agentv1 "github.com/codefly-dev/core/generated/go/codefly/services/agent/v1"
	"github.com/codefly-dev/core/resources"
)

// registerCommands registers agent-specific commands.
// NOTE: test and lint are standard Runtime RPCs — don't duplicate here.
func (s *Runtime) registerCommands() {
	s.RegisterCommand(&agentv1.CommandDefinition{
		Name:        "screenshot",
		Description: "Take a screenshot of the running frontend (requires Playwright)",
		Usage:       `screenshot {"path": "output.png", "url": "/"}`,
		Tags:        []string{"ui", "testing", "visual"},
	}, s.cmdScreenshot)

	s.RegisterCommand(&agentv1.CommandDefinition{
		Name:        "health",
		Description: "Check if the Next.js frontend is responding",
		Tags:        []string{"health", "diagnostic"},
	}, s.cmdHealth)

	s.RegisterCommand(&agentv1.CommandDefinition{
		Name:        "framework",
		Description: "Report the Next.js and React versions this service resolves",
		Tags:        []string{"info", "diagnostic", "dependencies"},
	}, s.cmdFramework)

	s.RegisterCommand(&agentv1.CommandDefinition{
		Name:        "routes",
		Description: "List all page routes in the Next.js app",
		Tags:        []string{"info", "routing"},
	}, s.cmdRoutes)

	s.RegisterCommand(&agentv1.CommandDefinition{
		Name:        "playwright",
		Description: "Run Playwright end-to-end tests",
		Usage:       `playwright {"target": "tests/e2e", "headed": false}`,
		Tags:        []string{"testing", "e2e", "browser"},
	}, s.cmdPlaywright)
}

func (s *Runtime) cmdScreenshot(ctx context.Context, args []string) (string, error) {
	if s.runner == nil {
		return "", fmt.Errorf("frontend is not running")
	}

	outputPath := "screenshot.png"
	targetURL := "/"
	for i, arg := range args {
		if arg == "--path" && i+1 < len(args) {
			outputPath = args[i+1]
		}
		if arg == "--url" && i+1 < len(args) {
			targetURL = args[i+1]
		}
	}

	addr, err := s.findHTTPAddress()
	if err != nil {
		return "", err
	}

	script := fmt.Sprintf(
		`const { chromium } = require('playwright');
		(async () => {
			const browser = await chromium.launch();
			const page = await browser.newPage();
			await page.goto('%s%s');
			await page.screenshot({ path: '%s', fullPage: true });
			await browser.close();
			console.log('Screenshot saved to %s');
		})();`, addr, targetURL, outputPath, outputPath)

	proc, err := s.runnerEnvironment.NewProcess("node", "-e", script)
	if err != nil {
		return "", fmt.Errorf("cannot create screenshot process: %w", err)
	}
	runErr := proc.Run(ctx)
	if runErr != nil {
		return "", fmt.Errorf("screenshot failed: %w", runErr)
	}
	return fmt.Sprintf("Screenshot saved to %s", outputPath), nil
}

func (s *Runtime) cmdHealth(ctx context.Context, _ []string) (string, error) {
	if s.runner == nil {
		return "NOT RUNNING", nil
	}
	addr, err := s.findHTTPAddress()
	if err != nil {
		return "", err
	}
	status, err := readiness.HTTPStatus(ctx, &http.Client{Timeout: 2 * time.Second}, addr)
	if err != nil {
		return fmt.Sprintf("UNHEALTHY: %v", err), nil
	}
	return fmt.Sprintf("HEALTHY: HTTP %d", status), nil
}

// cmdFramework answers the question the agent version cannot: this agent ships a
// scaffold, so from the first install onwards the framework version is selected
// by the application's manifest and lockfile, never by the agent release. It
// reads both rather than the installed tree, so it answers before any install
// and in every runtime mode.
func (s *Runtime) cmdFramework(_ context.Context, _ []string) (string, error) {
	manifest, err := readNodePackageManifest(s.sourceLocation)
	if err != nil {
		return "", err
	}
	lock, err := readNodePackageLock(s.sourceLocation)
	if err != nil {
		return "", err
	}

	var lines []string
	for _, name := range []string{"next", "react"} {
		declared := manifest.declaredVersion(name)
		if declared == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: declared %s, resolved %s", name, declared, resolvedOrUnpinned(lock, name)))
	}
	if lock == nil {
		lines = append(lines, "install: npm install — resolution is not pinned; commit package-lock.json so development, CI and the container build install the same versions")
	} else {
		lines = append(lines, "install: npm ci — pinned by package-lock.json")
	}
	return strings.Join(lines, "\n"), nil
}

func resolvedOrUnpinned(lock *nodePackageLock, name string) string {
	if version := lock.resolvedVersion(name); version != "" {
		return version
	}
	return "(not in lockfile)"
}

func (s *Runtime) cmdRoutes(ctx context.Context, _ []string) (string, error) {
	// Route `find` through the plugin's runner environment so a Docker-
	// mode nextjs agent searches its own mounted tree rather than the host.
	proc, err := s.runnerEnvironment.NewProcess("find", "src/app", "-name", "page.tsx", "-o", "-name", "page.ts")
	if err != nil {
		return "", fmt.Errorf("cannot list routes: %w", err)
	}
	var buf bytes.Buffer
	proc.WithOutput(&buf)
	if runErr := proc.Run(ctx); runErr != nil {
		return "", fmt.Errorf("cannot list routes: %w", runErr)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var routes []string
	for _, line := range lines {
		route := strings.TrimPrefix(line, "src/app")
		route = strings.TrimSuffix(route, "/page.tsx")
		route = strings.TrimSuffix(route, "/page.ts")
		if route == "" {
			route = "/"
		}
		routes = append(routes, route)
	}
	return fmt.Sprintf("Routes (%d):\n%s", len(routes), strings.Join(routes, "\n")), nil
}

func (s *Runtime) cmdPlaywright(ctx context.Context, args []string) (string, error) {
	if s.runner == nil {
		return "", fmt.Errorf("frontend is not running — start it first")
	}

	addr, err := s.findHTTPAddress()
	if err != nil {
		return "", err
	}

	// Build npx playwright command
	pwArgs := []string{"playwright", "test"}
	headed := false
	for _, arg := range args {
		switch arg {
		case "--headed":
			headed = true
		default:
			pwArgs = append(pwArgs, arg)
		}
	}
	if headed {
		pwArgs = append(pwArgs, "--headed")
	}

	// Route through NativeProc so Playwright inherits Setpgid + pgid-file
	// tracking. Raw exec.CommandContext here was the worst orphan source
	// in this repo: Chromium/Webkit detach from the npx parent on purpose,
	// and without a recorded pgroup they survived every form of CLI death,
	// holding ports and hundreds of MB of RAM until a manual kill.
	proc, err := s.runnerEnvironment.NewProcess("npx", pwArgs...)
	if err != nil {
		return "", fmt.Errorf("cannot create playwright process: %w", err)
	}
	var outBuf bytes.Buffer
	proc.WithOutput(&outBuf)
	proc.WithEnvironmentVariables(ctx,
		&resources.EnvironmentVariable{Key: "BASE_URL", Value: addr},
		&resources.EnvironmentVariable{Key: "PLAYWRIGHT_BASE_URL", Value: addr},
	)
	runErr := proc.Run(ctx)
	output := outBuf.String()
	if runErr != nil {
		return output, fmt.Errorf("playwright tests failed: %w", runErr)
	}
	return output, nil
}

func (s *Runtime) findHTTPAddress() (string, error) {
	net, err := resources.FindNetworkInstanceInNetworkMappings(
		context.Background(), s.NetworkMappings, s.HttpEndpoint, resources.NewNativeNetworkAccess())
	if err != nil {
		return "", fmt.Errorf("cannot find HTTP address: %w", err)
	}
	return net.Address, nil
}
