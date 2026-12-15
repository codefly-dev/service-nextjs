package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"
)

func TestFactoryTemplateUsesExplicitApplicationOwnedComposition(t *testing.T) {
	t.Parallel()

	packageData, err := fs.ReadFile(factoryFS, "templates/factory/code/package.json")
	if err != nil {
		t.Fatalf("read factory package.json: %v", err)
	}
	var manifest struct {
		Workspaces      []string          `json:"workspaces"`
		Scripts         map[string]string `json:"scripts"`
		Overrides       map[string]string `json:"overrides"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(packageData, &manifest); err != nil {
		t.Fatalf("parse factory package.json: %v", err)
	}
	if len(manifest.Workspaces) != 1 || manifest.Workspaces[0] != "packages/*" {
		t.Fatalf("workspaces = %v, want [packages/*]", manifest.Workspaces)
	}
	if manifest.Scripts["typecheck"] != "tsc --noEmit" {
		t.Fatalf("typecheck script = %q", manifest.Scripts["typecheck"])
	}
	if manifest.Scripts["lint"] != "eslint" {
		t.Fatalf("lint must remain read-only, got %q", manifest.Scripts["lint"])
	}
	if manifest.Scripts["fix"] != "biome check --write ." || manifest.Scripts["format"] != "biome format --write ." {
		t.Fatalf("safe fix scripts = fix:%q format:%q", manifest.Scripts["fix"], manifest.Scripts["format"])
	}
	if manifest.DevDependencies["@biomejs/biome"] != "^2.5.15" {
		t.Fatalf("Biome version = %q", manifest.DevDependencies["@biomejs/biome"])
	}
	if manifest.DevDependencies["babel-plugin-react-compiler"] != "1.0.0" {
		t.Fatalf("React Compiler version = %q", manifest.DevDependencies["babel-plugin-react-compiler"])
	}
	for name, version := range map[string]string{
		"next":      "16.4.6",
		"react":     "19.3.1",
		"react-dom": "19.3.1",
	} {
		if manifest.Dependencies[name] != version {
			t.Fatalf("%s version = %q, want %q", name, manifest.Dependencies[name], version)
		}
	}
	for _, unused := range []string{"next-themes", "shadcn"} {
		if _, ok := manifest.Dependencies[unused]; ok {
			t.Fatalf("unused dependency %q must not ship in the factory", unused)
		}
	}
	biomeConfig, err := fs.ReadFile(factoryFS, "templates/factory/code/biome.json")
	if err != nil || !strings.Contains(string(biomeConfig), "schemas/2.5.15/schema.json") {
		t.Fatalf("Biome config is missing or unpinned: err=%v content=%s", err, biomeConfig)
	}
	if manifest.Overrides["postcss"] != "8.5.28" {
		t.Fatalf("postcss override = %q", manifest.Overrides["postcss"])
	}
	if manifest.Overrides["sharp"] != "0.35.4" {
		t.Fatalf("sharp override = %q", manifest.Overrides["sharp"])
	}

	for _, legacy := range []string{
		"templates/factory/code/src/lib/framework/plugin.ts",
		"templates/factory/code/src/plugins/index.ts",
	} {
		if _, err := fs.Stat(factoryFS, legacy); err == nil {
			t.Fatalf("legacy plugin path still embedded: %s", legacy)
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stat %s: %v", legacy, err)
		}
	}

	providers, err := fs.ReadFile(factoryFS, "templates/factory/code/src/lib/providers.tsx")
	if err != nil {
		t.Fatalf("read providers template: %v", err)
	}
	providerSource := string(providers)
	for _, forbidden := range []string{"@/plugins", "plugins.reduce", "self-register", "next-themes", "<script"} {
		if strings.Contains(providerSource, forbidden) {
			t.Fatalf("providers template contains legacy composition %q", forbidden)
		}
	}
	nextConfig, err := fs.ReadFile(factoryFS, "templates/factory/code/next.config.ts")
	if err != nil || !strings.Contains(string(nextConfig), "reactCompiler: true") {
		t.Fatalf("Next config must enable React Compiler: err=%v content=%s", err, nextConfig)
	}
	// The dev watcher must be pinned to this service directory. Without an
	// explicit turbopack.root, Turbopack infers the root from an outer lockfile
	// and watches the whole (churning) parent worktree, pegging a CPU core.
	for _, required := range []string{"turbopack", "root:", "import.meta.url"} {
		if !strings.Contains(string(nextConfig), required) {
			t.Fatalf("Next config must pin the Turbopack watch root (missing %q): %s", required, nextConfig)
		}
	}

	packageGuide, err := fs.ReadFile(factoryFS, "templates/factory/code/packages/README.md")
	if err != nil {
		t.Fatalf("read package guide: %v", err)
	}
	for _, required := range []string{"explicit", "application", "Do not add filesystem scanning"} {
		if !strings.Contains(string(packageGuide), required) {
			t.Fatalf("package guide does not document %q", required)
		}
	}
}

func TestBuilderTemplateInstallsWorkspaceGraphReproducibly(t *testing.T) {
	t.Parallel()

	dockerfile, err := fs.ReadFile(builderFS, "templates/builder/Dockerfile.tmpl")
	if err != nil {
		t.Fatalf("read Dockerfile template: %v", err)
	}
	source := string(dockerfile)
	for _, required := range []string{
		"FROM {{.NodeImage}} AS base",
		"COPY src/ /src/",
		"COPY service.codefly.yaml /service.codefly.yaml",
		"RUN npm ci",
		"RUN node /codefly/next-build.cjs",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("Dockerfile template missing %q", required)
		}
	}
	copySource := strings.Index(source, "COPY src/ /src/")
	install := strings.Index(source, "RUN npm ci")
	copyInstalled := strings.Index(source, "COPY --from=deps /src/ /src/")
	build := strings.Index(source, "RUN node /codefly/next-build.cjs")
	if !(copySource < install && install < copyInstalled && copyInstalled < build) {
		t.Fatal("build must use the complete source and clean workspace installs from the dependency stage")
	}
	ignore, err := fs.ReadFile(builderFS, "templates/builder/dockerignore.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, excluded := range []string{"**/node_modules", "**/.next", "**/.git"} {
		if !strings.Contains(string(ignore), excluded) {
			t.Fatalf("recipe must exclude host artifacts at every source/workspace depth: %s", excluded)
		}
	}
	if strings.Contains(source, "node:{{.NodeVersion}}") {
		t.Fatal("Dockerfile template must not use the floating Node major tag")
	}
	for _, productSpecific := range []string{"CODEFLY_SDK_JS_COMMIT", "/sdk-js"} {
		if strings.Contains(source, productSpecific) {
			t.Fatalf("generic Dockerfile template contains product-specific dependency %q", productSpecific)
		}
	}
	if !strings.Contains(NodeImage, "@sha256:") {
		t.Fatalf("NodeImage is not digest-pinned: %q", NodeImage)
	}
	rendered := &bytes.Buffer{}
	parsed, err := template.New("Dockerfile").Parse(source)
	if err != nil {
		t.Fatalf("parse Dockerfile template: %v", err)
	}
	if err := parsed.Execute(rendered, DockerTemplating{SourceDir: "code", NodeImage: NodeImage}); err != nil {
		t.Fatalf("render Dockerfile template: %v", err)
	}
	if !strings.HasPrefix(rendered.String(), "FROM "+NodeImage+" AS base") {
		t.Fatal("rendered Dockerfile does not use the pinned Node image")
	}
}

func TestBuilderTemplateRendersDeclaredBuildArgsBeforeBuild(t *testing.T) {
	t.Parallel()

	dockerfile, err := fs.ReadFile(builderFS, "templates/builder/Dockerfile.tmpl")
	if err != nil {
		t.Fatalf("read Dockerfile template: %v", err)
	}
	parsed, err := template.New("Dockerfile").Parse(string(dockerfile))
	if err != nil {
		t.Fatalf("parse Dockerfile template: %v", err)
	}

	// With build-args declared, each becomes an ARG promoted to an ENV, ahead of
	// the build step so `next build` reads it.
	rendered := &bytes.Buffer{}
	if err := parsed.Execute(rendered, DockerTemplating{
		SourceDir: "code",
		NodeImage: NodeImage,
		BuildArgs: []string{"FRONTEND_SKIN_RUNTIME", "OTHER_FLAG"},
	}); err != nil {
		t.Fatalf("render Dockerfile template: %v", err)
	}
	out := rendered.String()
	for _, required := range []string{
		"ARG FRONTEND_SKIN_RUNTIME",
		"ENV FRONTEND_SKIN_RUNTIME=$FRONTEND_SKIN_RUNTIME",
		"ARG OTHER_FLAG",
		"ENV OTHER_FLAG=$OTHER_FLAG",
	} {
		if !strings.Contains(out, required) {
			t.Fatalf("rendered Dockerfile missing %q:\n%s", required, out)
		}
	}
	if strings.Index(out, "ARG FRONTEND_SKIN_RUNTIME") > strings.Index(out, "RUN node /codefly/next-build.cjs") {
		t.Fatal("build-args must be declared before the build step")
	}

	// With no build-args declared, no stray ARG/ENV is emitted.
	bare := &bytes.Buffer{}
	if err := parsed.Execute(bare, DockerTemplating{SourceDir: "code", NodeImage: NodeImage}); err != nil {
		t.Fatalf("render Dockerfile template: %v", err)
	}
	if strings.Contains(bare.String(), "\nARG ") {
		t.Fatalf("no build-args declared, but Dockerfile emitted an ARG:\n%s", bare.String())
	}
}

func TestHealthProbePathIsScaffoldedAsARouteHandler(t *testing.T) {
	t.Parallel()

	deployment, err := fs.ReadFile(deploymentFS, "templates/deployment/kustomize/base/deployment.yaml.tmpl")
	if err != nil {
		t.Fatalf("read deployment template: %v", err)
	}

	// Every httpGet probe (startup, readiness, liveness) must resolve to a
	// scaffolded route, not just one of them — repointing a single probe at an
	// unscaffolded path is exactly the reported failure. Anchoring on httpGet
	// avoids the other `path:` keys in the manifest (volume mounts, subPaths).
	probes := regexp.MustCompile(`httpGet:\s*\n\s*path:\s*(\S+)`).FindAllStringSubmatch(string(deployment), -1)
	if len(probes) == 0 {
		t.Fatal("deployment template declares no httpGet probes")
	}

	// App Router accepts GET as a function or a const, sync or async.
	getHandler := regexp.MustCompile(`export\s+(?:async\s+)?function\s+GET\b|export\s+const\s+GET\b`)
	for _, probe := range probes {
		// App Router maps src/app/<segments>/route.ts to /<segments>.
		probePath := strings.Trim(probe[1], `"'`)
		routeFile := "templates/factory/code/src/app" + probePath + "/route.ts"
		route, err := fs.ReadFile(factoryFS, routeFile)
		if err != nil {
			t.Fatalf("probe path %s has no scaffolded route (%s): %v", probePath, routeFile, err)
		}
		if !getHandler.Match(route) {
			t.Fatalf("health route %s must export a GET handler, got:\n%s", routeFile, route)
		}
	}
}

func TestDeploymentIdentityMatchesContainerIdentity(t *testing.T) {
	t.Parallel()

	deployment, err := fs.ReadFile(deploymentFS, "templates/deployment/kustomize/base/deployment.yaml.tmpl")
	if err != nil {
		t.Fatalf("read deployment template: %v", err)
	}
	source := string(deployment)
	for _, required := range []string{"runAsUser: 1001", "runAsGroup: 1001", "fsGroup: 1001"} {
		if !strings.Contains(source, required) {
			t.Fatalf("deployment template missing %q", required)
		}
	}
	if strings.Contains(source, "runAsUser: 1000\n") || strings.Contains(source, "runAsGroup: 1000\n") {
		t.Fatal("deployment identity drifted from the Dockerfile nextjs:nodejs user")
	}
}

// Every external image the emitted recipe builds FROM must be pinned by digest:
// a floating tag lets an unchanged recipe resolve to different bytes on a later
// build, which is the whole reason the recipe is emitted rather than improvised.
// This runs over the RENDERED Dockerfile in both modes, so {{.NodeImage}} is
// checked as the image it actually becomes and neither runner arm — nginx for
// static, the Node base for SSR — can regress to a tag unnoticed.
func TestRenderedDockerfilePinsEveryExternalImageByDigest(t *testing.T) {
	t.Parallel()

	dockerfile, err := fs.ReadFile(builderFS, "templates/builder/Dockerfile.tmpl")
	if err != nil {
		t.Fatalf("read Dockerfile template: %v", err)
	}
	parsed, err := template.New("Dockerfile").Parse(string(dockerfile))
	if err != nil {
		t.Fatalf("parse Dockerfile template: %v", err)
	}

	fromLine := regexp.MustCompile(`(?im)^FROM\s+(?:--platform=\S+\s+)?(\S+)(?:\s+AS\s+(\S+))?[ \t]*$`)
	for _, static := range []bool{true, false} {
		rendered := &bytes.Buffer{}
		if err := parsed.Execute(rendered, DockerTemplating{SourceDir: "code", NodeImage: NodeImage, Static: static}); err != nil {
			t.Fatalf("static=%v: render Dockerfile: %v", static, err)
		}
		out := rendered.String()
		froms := fromLine.FindAllStringSubmatch(out, -1)
		if len(froms) == 0 {
			t.Fatalf("static=%v: rendered Dockerfile declares no FROM:\n%s", static, out)
		}

		stages := map[string]bool{}
		runner := ""
		for _, from := range froms {
			image, stage := from[1], strings.ToLower(from[2])
			// A FROM naming an earlier stage inherits that stage's pin; anything
			// else is pulled from a registry and must name its digest.
			if !stages[strings.ToLower(image)] && !strings.Contains(image, "@sha256:") {
				t.Fatalf("static=%v: FROM %s is neither an earlier stage nor digest-pinned", static, image)
			}
			if stage != "" {
				stages[stage] = true
			}
			if stage == "runner" {
				runner = image
			}
		}
		if runner == "" {
			t.Fatalf("static=%v: rendered Dockerfile defines no runner stage", static)
		}
		// Both arms must keep serving what they serve: nginx over the static
		// export, the Node base for the standalone server.
		if static {
			if !strings.HasPrefix(runner, "nginx:") {
				t.Fatalf("static runner is %q, want a pinned nginx image", runner)
			}
			for _, required := range []string{"COPY --from=builder /codefly/runtime/ /usr/share/nginx/html", `CMD ["nginx", "-g", "daemon off;"]`} {
				if !strings.Contains(out, required) {
					t.Fatalf("static runner missing %q", required)
				}
			}
		} else {
			if runner != "base" {
				t.Fatalf("SSR runner is %q, want the shared base stage", runner)
			}
			// Trimming npm/corepack/yarn out of the SSR runtime is deliberate:
			// the served image ships a server, not a package manager.
			for _, required := range []string{"/usr/local/lib/node_modules/corepack", "/opt/yarn-v1.22.22", "/usr/local/bin/yarnpkg", `CMD ["node", "server.js"]`} {
				if !strings.Contains(out, required) {
					t.Fatalf("SSR runner missing %q", required)
				}
			}
		}
	}
}

// The apk layer is the one build input that cannot honestly be pinned here:
// libc6-compat is a virtual name apk resolves to gcompat plus gcompat's own
// dependencies, so an `=<version>` pin constrains one package of three, and
// Alpine's branch index carries only the current revision of each, so a pinned
// revision becomes an unbuildable recipe rather than a stale one. The resolved
// set is therefore recorded into both runtime images, where the digest the CLI
// captures makes it retrievable.
func TestBuilderTemplateRecordsTheResolvedOSPackageSetInBothRunners(t *testing.T) {
	t.Parallel()

	dockerfile, err := fs.ReadFile(builderFS, "templates/builder/Dockerfile.tmpl")
	if err != nil {
		t.Fatalf("read Dockerfile template: %v", err)
	}
	source := string(dockerfile)

	install := strings.Index(source, "apk add --no-cache libc6-compat")
	record := strings.Index(source, "apk info -v | sort > /codefly/apk-packages.txt")
	if install < 0 {
		t.Fatal("deps stage no longer installs libc6-compat")
	}
	if record < 0 {
		t.Fatal("deps stage must record the resolved apk package set to /codefly/apk-packages.txt")
	}
	if install > record {
		t.Fatal("the package set must be recorded after the install, or it omits what was installed")
	}

	parsed, err := template.New("Dockerfile").Parse(source)
	if err != nil {
		t.Fatalf("parse Dockerfile template: %v", err)
	}
	for _, static := range []bool{true, false} {
		rendered := &bytes.Buffer{}
		if err := parsed.Execute(rendered, DockerTemplating{SourceDir: "code", NodeImage: NodeImage, Static: static}); err != nil {
			t.Fatalf("static=%v: render Dockerfile: %v", static, err)
		}
		// Evidence that stays in a discarded build stage is not evidence.
		if !strings.Contains(rendered.String(), "COPY --from=deps /codefly/apk-packages.txt /codefly/apk-packages.txt") {
			t.Fatalf("static=%v: runtime image does not carry the recorded package set", static)
		}
	}
}

// The recipe's ports come from the agent's port constants, the same ones the
// kustomize bundle renders: a number typed into the template could drift from
// the Service's targetPort without any test noticing.
func TestRenderedDockerfilePortsComeFromTheAgentPortConstants(t *testing.T) {
	t.Parallel()

	dockerfile, err := fs.ReadFile(builderFS, "templates/builder/Dockerfile.tmpl")
	if err != nil {
		t.Fatalf("read Dockerfile template: %v", err)
	}
	if literal := regexp.MustCompile(`(?m)^(EXPOSE|ENV PORT=)\s*\d+`).FindString(string(dockerfile)); literal != "" {
		t.Fatalf("Dockerfile template hardcodes a port: %q", literal)
	}
	parsed, err := template.New("Dockerfile").Parse(string(dockerfile))
	if err != nil {
		t.Fatalf("parse Dockerfile template: %v", err)
	}
	for _, tc := range []struct {
		static bool
		want   []string
	}{
		{static: false, want: []string{fmt.Sprintf("\nEXPOSE %d\n", containerPort), fmt.Sprintf("\nENV PORT=%d\n", containerPort)}},
		{static: true, want: []string{fmt.Sprintf("\nEXPOSE %d\n", staticContainerPort)}},
	} {
		rendered := &bytes.Buffer{}
		if err := parsed.Execute(rendered, DockerTemplating{SourceDir: "code", NodeImage: NodeImage, Static: tc.static}); err != nil {
			t.Fatalf("static=%v: render Dockerfile: %v", tc.static, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(rendered.String(), want) {
				t.Fatalf("static=%v: rendered Dockerfile missing %q:\n%s", tc.static, want, rendered.String())
			}
		}
		if got := strings.Count(rendered.String(), "\nEXPOSE "); got != 1 {
			t.Fatalf("static=%v: rendered Dockerfile has %d EXPOSE lines, want 1", tc.static, got)
		}
	}
}

// Next rewrites next-env.d.ts on every run to name that run's output
// directory, which differs by scope. A scaffold that committed it would have a
// tracked file change whenever the service runs.
func TestFactoryLeavesNextGeneratedDeclarationsUntracked(t *testing.T) {
	if _, err := fs.Stat(factoryFS, "templates/factory/code/next-env.d.ts"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the scaffold ships next-env.d.ts: %v", err)
	}
	ignored, err := fs.ReadFile(factoryFS, "templates/factory/code/.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(string(ignored), "\n"), "next-env.d.ts") {
		t.Fatalf("the scaffold does not ignore next-env.d.ts:\n%s", ignored)
	}
	// The ambient types a fresh checkout's typecheck needs are committed
	// under a name Next does not write.
	ambient, err := fs.ReadFile(factoryFS, "templates/factory/code/src/next.d.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, reference := range []string{`/// <reference types="next" />`, `/// <reference types="next/image-types/global" />`} {
		if !strings.Contains(string(ambient), reference) {
			t.Fatalf("src/next.d.ts lacks %s", reference)
		}
	}
}
