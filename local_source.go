package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The CLI owns checkout selection and package builds. The runtime owns only
// the private copy's lifetime. A failed stage leaves the checkout untouched.
func stageLocalNodeService(ctx context.Context, service, project string) (scratch, staged string, err error) {
	if os.Getenv("CODEFLY_LOCAL_SOURCE_ROOT") == "" && os.Getenv("CODEFLY_LOCAL_SOURCE_BRANCH") == "" {
		return "", project, nil
	}
	service, err = filepath.EvalSymlinks(service)
	if err != nil {
		return "", "", err
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(service, project)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("expected Node.js project %s inside service %s", project, service)
	}
	binary := os.Getenv("CODEFLY_BINARY")
	if binary == "" {
		return "", "", fmt.Errorf("local Node.js source selection requires CODEFLY_BINARY from the invoking CLI")
	}
	scratch, err = os.MkdirTemp("", "codefly-nextjs-")
	if err != nil {
		return "", "", err
	}
	cmd := exec.CommandContext(ctx, binary, "local-npm-service", service, project)
	cmd.Dir = scratch
	out, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(scratch)
		return "", "", fmt.Errorf("stage selected Node.js sources for %s: %w: %s", project, err, strings.TrimSpace(string(out)))
	}
	return scratch, filepath.Join(scratch, "service", rel), nil
}
