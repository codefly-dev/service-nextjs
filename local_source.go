package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/codefly-dev/core/wool"
)

// One agent process can be stopped and started several times. Keep its stages
// until Destroy or terminal agent exit, including the temporary npm package
// builds launched by the CLI installer.
type localStageOwner struct {
	mu   sync.Mutex
	root string
}

func (owner *localStageOwner) release() error {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.root == "" {
		return nil
	}
	if err := os.RemoveAll(owner.root); err != nil {
		return err
	}
	owner.root = ""
	return nil
}

// The CLI owns checkout selection and package builds. The runtime owns only
// the private copy's lifetime. A failed stage leaves the checkout untouched.
func (owner *localStageOwner) stage(ctx context.Context, service, project string) (scratch, staged string, err error) {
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
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.root == "" {
		owner.root, err = os.MkdirTemp("", "codefly-next-runtime-")
		if err != nil {
			return "", "", err
		}
	}
	scratch, err = os.MkdirTemp(owner.root, "codefly-nextjs-")
	if err != nil {
		return "", "", err
	}
	cmd := exec.CommandContext(ctx, binary, "local-npm-service", service, project)
	cmd.Dir = scratch
	cmd.Env = append(os.Environ(), "TMPDIR="+owner.root, "TMP="+owner.root, "TEMP="+owner.root)
	if output, err := cmd.Output(); err != nil {
		_ = os.RemoveAll(scratch)
		failure := fmt.Errorf("stage selected Node.js sources for %s%s: %w", project, stageFailureCause(err, output), err)
		// The lifecycle stream emits just "Failed" and other services may
		// continue starting for minutes. Record this service's cause now.
		wool.Get(ctx).Error(failure.Error())
		return "", "", failure
	}
	return scratch, filepath.Join(scratch, "service", rel), nil
}

// npm and registry output can contain secrets. Only the package marker and
// recognized npm failure codes belong in the service log or lifecycle status.
const stagePackageName = `(?:@[a-z0-9_.-]+/)?[a-z0-9][a-z0-9_.-]{0,213}`

var unresolvedStagePackage = regexp.MustCompile(`expected one local source for ` + stagePackageName + `, found [0-9]+`)
var failedStagePackage = regexp.MustCompile(`(?m)^codefly: local npm package failed: (` + stagePackageName + `)\r?$`)
var failedNpmCode = regexp.MustCompile(`(?mi)^npm (?:error|err!) code (ENOTFOUND|EAI_AGAIN|ENETUNREACH|ECONNRESET|ECONNREFUSED|ETIMEDOUT|ENOTCACHED|EINTEGRITY|ERESOLVE|E401|E403|E404|ENOSPC|EACCES|ENOENT)\r?$`)

func stageFailureCause(err error, stdout []byte) string {
	var failed *exec.ExitError
	if !errors.As(err, &failed) {
		return ""
	}
	// Source selection fails before the installer starts. The CLI may render
	// this error to stdout; report its name and count, omitting the raw paths.
	for _, stream := range [][]byte{failed.Stderr, stdout} {
		if match := unresolvedStagePackage.Find(stream); match != nil {
			return " (" + string(match) + ")"
		}
	}
	var details []string
	if match := failedStagePackage.FindSubmatch(failed.Stderr); match != nil {
		details = append(details, "package "+string(match[1]))
	}
	if match := failedNpmCode.FindSubmatch(failed.Stderr); match != nil {
		details = append(details, "npm "+strings.ToUpper(string(match[1])))
	}
	if len(details) == 0 {
		return ""
	}
	return " (" + strings.Join(details, ", ") + ")"
}
