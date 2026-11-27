package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/codefly-dev/core/resources"
)

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func selectedModuleDirectories(ctx context.Context, project string, declared map[string]string, explicit []*resources.EnvironmentVariable) ([]*resources.EnvironmentVariable, error) {
	if len(declared) == 0 {
		return nil, nil
	}
	module, err := resources.FindUpFrom[resources.Module](ctx, project)
	if err != nil {
		return nil, err
	}
	if module == nil {
		return nil, fmt.Errorf("no owning module for selected project %s", project)
	}
	root, err := filepath.EvalSymlinks(*module)
	if err != nil {
		return nil, err
	}
	var variables []*resources.EnvironmentVariable
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		path := declared[name]
		if !environmentName.MatchString(name) || !filepath.IsLocal(path) {
			return nil, fmt.Errorf("invalid local module directory %q for %q", path, name)
		}
		if slices.ContainsFunc(explicit, func(v *resources.EnvironmentVariable) bool { return v.Key == name }) {
			continue
		}
		directory, err := filepath.EvalSymlinks(filepath.Join(root, path))
		if err != nil {
			return nil, fmt.Errorf("local module directory for %s: %w", name, err)
		}
		relative, err := filepath.Rel(root, directory)
		if err != nil || !filepath.IsLocal(relative) {
			return nil, fmt.Errorf("local directory for %s escapes the owning module", name)
		}
		info, err := os.Stat(directory)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("local module path %s for %s must be a directory", path, name)
		}
		variables = append(variables, resources.Env(name, directory))
	}
	return variables, nil
}
