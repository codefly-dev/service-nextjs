package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/codefly-dev/core/agents/services"
	agenttesting "github.com/codefly-dev/core/agents/testing"
	basev1 "github.com/codefly-dev/core/generated/go/codefly/base/v1"
	builderv1 "github.com/codefly-dev/core/generated/go/codefly/services/builder/v1"
	"github.com/codefly-dev/core/resources"
	"github.com/codefly-dev/core/standards"
	"github.com/stretchr/testify/require"
)

func TestDeploymentTemplates(t *testing.T) {
	agenttesting.AssertKustomizeTemplates(t, deploymentFS, &deploymentTemplateParameters{
		ServicePorts:  []servicePort{{Port: containerPort}},
		ContainerPort: containerPort,
	})
}

func TestDeployProfiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses a POSIX shell")
	}
	binDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "kubectl"), []byte("#!/bin/sh\ncat >/dev/null\n"), 0o755))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := context.Background()
	identity, environment := testIdentity(t, t.TempDir())
	builder := NewBuilder(NewService())
	_, err := builder.Load(ctx, &builderv1.LoadRequest{
		Identity:     identity,
		CreationMode: &builderv1.CreationMode{Communicate: false},
	})
	require.NoError(t, err)
	environmentProto, err := environment.Proto()
	require.NoError(t, err)

	tests := []struct {
		name                    string
		profile                 builderv1.KubernetesOutputProfile
		validateServerSide      bool
		serverSideValidation    builderv1.KubernetesManifestValidation_Status
		restricted              bool
		secretReferences        map[string]*builderv1.KubernetesSecretKeyReference
		dependencyConfiguration []*basev1.Configuration
	}{
		{
			name:                 "ephemeral local apply",
			profile:              builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_EPHEMERAL_LOCAL_APPLY_V1,
			serverSideValidation: builderv1.KubernetesManifestValidation_STATUS_NOT_RUN,
			dependencyConfiguration: []*basev1.Configuration{{
				Origin: "module/dependency",
				Infos: []*basev1.ConfigurationInformation{{
					Name: "auth",
					ConfigurationValues: []*basev1.ConfigurationValue{{
						Key:    "CODEFLY_TEST_SECRET",
						Value:  "secret",
						Secret: true,
					}},
				}},
			}},
		},
		{
			name:                 "restricted portable",
			profile:              builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_RESTRICTED_PORTABLE_V1,
			validateServerSide:   true,
			serverSideValidation: builderv1.KubernetesManifestValidation_STATUS_PASSED,
			restricted:           true,
			secretReferences: map[string]*builderv1.KubernetesSecretKeyReference{
				"CODEFLY_TEST_SECRET": {
					Name:     "external-secret",
					Key:      "password",
					Optional: true,
				},
			},
		},
		{
			name:                 "restricted portable without secret references",
			profile:              builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_RESTRICTED_PORTABLE_V1,
			validateServerSide:   true,
			serverSideValidation: builderv1.KubernetesManifestValidation_STATUS_PASSED,
			restricted:           true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			destination := t.TempDir()
			response, err := builder.Deploy(ctx, &builderv1.DeploymentRequest{
				Environment:                environmentProto,
				DependenciesConfigurations: test.dependencyConfiguration,
				Deployment: &builderv1.Deployment{
					Kind: &builderv1.Deployment_Kubernetes{
						Kubernetes: &builderv1.KubernetesDeployment{
							Namespace:   "codefly-test",
							Destination: destination,
							BuildContext: &builderv1.DockerBuildContext{
								DockerRepository: "registry.example.com",
								ImageDigest:      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
							},
							Profile:              test.profile,
							ValidateServerSide:   test.validateServerSide,
							ValidationKubeconfig: filepath.Join(binDir, "kubeconfig"),
							ValidationContext:    "k3d-codefly-test",
							SecretReferences:     test.secretReferences,
						},
					},
				},
			})
			require.NoError(t, err)
			require.Equal(t, builderv1.DeploymentStatus_SUCCESS, response.GetState().GetState())
			output := response.GetDeployment().GetKubernetes()
			require.Equal(t, test.profile, output.GetProfile())
			require.Equal(t, services.KubernetesManifestContractVersion, output.GetContractVersion())
			require.Equal(t, builderv1.KubernetesManifestValidation_STATUS_PASSED, output.GetValidation().GetStaticValidation())
			require.Equal(t, test.serverSideValidation, output.GetValidation().GetServerSideValidation())
			require.Equal(t, test.restricted, output.GetValidation().GetRestricted())

			deployment := readDeploymentFile(t, destination, "base", "deployment.yaml")
			if test.profile == builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_EPHEMERAL_LOCAL_APPLY_V1 {
				namespace := readDeploymentFile(t, destination, "base", "namespace.yaml")
				require.Contains(t, namespace, "kind: Namespace")
				require.Contains(t, namespace, "app.kubernetes.io/managed-by: codefly")

				secret := readDeploymentFile(t, destination, "overlays", environment.Name, "secret.yaml")
				require.Contains(t, secret, "kind: Secret")
				require.Contains(t, secret, "c2VjcmV0")
				require.Contains(t, deployment, "name: frontend-secret")
				require.NotContains(t, deployment, "external-secret")
				return
			}

			requireNoDeploymentFile(t, destination, "base", "namespace.yaml")
			requireNoDeploymentFile(t, destination, "overlays", environment.Name, "secret.yaml")
			require.NotContains(t, readDeploymentFile(t, destination, "base", "kustomization.yaml"), "namespace.yaml")
			require.NotContains(t, readDeploymentFile(t, destination, "overlays", environment.Name, "kustomization.yaml"), "secret.yaml")
			require.Contains(t, deployment, "image: registry.example.com/mod/frontend@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
			require.NotContains(t, deployment, "name: frontend-secret")
			if len(test.secretReferences) == 0 {
				require.NotContains(t, deployment, "\n          env:\n")
				require.NotContains(t, deployment, "secretKeyRef:")
			} else {
				require.Contains(t, deployment, "name: CODEFLY_TEST_SECRET")
				require.Contains(t, deployment, "name: external-secret")
				require.Contains(t, deployment, "key: password")
				require.Contains(t, deployment, "optional: true")
			}

			require.NoError(t, filepath.WalkDir(destination, func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				content, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				require.NotContains(t, string(content), "kind: Secret")
				require.NotContains(t, string(content), "kind: Namespace")
				require.NotContains(t, string(content), "stringData:")
				require.NotContains(t, string(content), "c2VjcmV0")
				return nil
			}))
		})
	}
}

func TestDeployRendersConfigMounts(t *testing.T) {
	identity, environment := testIdentity(t, t.TempDir())
	environmentProto, err := environment.Proto()
	require.NoError(t, err)

	deployment := deployConfigMounts(t, identity, environmentProto, []ConfigMount{{
		Name:      "skin",
		ConfigMap: "frontend-skin",
		MountPath: "/etc/codefly/skin",
		Optional:  true,
	}})

	require.Contains(t, deployment, "            - name: skin\n              mountPath: /etc/codefly/skin\n              readOnly: true\n")
	require.Contains(t, deployment, "        - name: skin\n          configMap:\n            name: frontend-skin\n            optional: true\n")
}

func TestDeployRendersSpecEnvironmentAsContainerEnv(t *testing.T) {
	ctx := context.Background()
	identity, environment := testIdentity(t, t.TempDir())
	environmentProto, err := environment.Proto()
	require.NoError(t, err)

	builder := NewBuilder(NewService())
	_, err = builder.Load(ctx, &builderv1.LoadRequest{
		Identity:     identity,
		CreationMode: &builderv1.CreationMode{Communicate: false},
	})
	require.NoError(t, err)
	builder.Settings.Environment = map[string]string{"FRONTEND_SKIN_DIR": "/etc/codefly/skin"}

	destination := t.TempDir()
	response, err := builder.Deploy(ctx, &builderv1.DeploymentRequest{
		Environment: environmentProto,
		Deployment: &builderv1.Deployment{
			Kind: &builderv1.Deployment_Kubernetes{
				Kubernetes: &builderv1.KubernetesDeployment{
					Namespace:   "codefly-test",
					Destination: destination,
					BuildContext: &builderv1.DockerBuildContext{
						DockerRepository: "registry.example.com",
						ImageDigest:      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					},
					Profile: builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_RESTRICTED_PORTABLE_V1,
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, builderv1.DeploymentStatus_SUCCESS, response.GetState().GetState())

	// The env var lands in the deploy ConfigMap, which the container consumes
	// through the base deployment's envFrom.
	configMap := readDeploymentFile(t, destination, "overlays", environment.Name, "configmap.yaml")
	require.Contains(t, configMap, "FRONTEND_SKIN_DIR: \"/etc/codefly/skin\"")

	// The entry must go into the per-deploy scoped manager, never the
	// service-wide manager the runtime reads via All() — otherwise a deploy
	// would leak spec.environment into a later local run.
	all, err := builder.EnvironmentVariables.All()
	require.NoError(t, err)
	for _, env := range all {
		require.NotEqual(t, "FRONTEND_SKIN_DIR", env.Key,
			"spec.environment must not leak into the service-wide env manager")
	}
}

func TestDeployConfigMountsDeriveVolumeNamesAndRenderDeterministically(t *testing.T) {
	identity, environment := testIdentity(t, t.TempDir())
	// A fixed naming identity keeps two independent renders comparable, matching
	// how the manifest guard checks determinism.
	environment.NamingScope = ""
	environmentProto, err := environment.Proto()
	require.NoError(t, err)

	mounts := []ConfigMount{
		{ConfigMap: "frontend-skin", MountPath: "/etc/codefly/skin"},
		{ConfigMap: "frontend-skin", MountPath: "/etc/codefly/skin-alt"},
		{Name: "theme", ConfigMap: "frontend-theme", MountPath: "/etc/codefly/theme", Optional: true},
	}

	deployment := deployConfigMounts(t, identity, environmentProto, mounts)

	// An empty name derives a DNS-1123 volume name from the ConfigMap, kept
	// unique when the same ConfigMap is mounted twice.
	require.Contains(t, deployment, "        - name: frontend-skin\n")
	require.Contains(t, deployment, "        - name: frontend-skin-2\n")
	require.Contains(t, deployment, "        - name: theme\n")
	// Optional defaults to false and still renders explicitly.
	require.Contains(t, deployment, "            optional: false\n")

	require.Equal(t, deployment, deployConfigMounts(t, identity, environmentProto, mounts),
		"config mount rendering must be deterministic across independent renders")
}

func deployConfigMounts(t *testing.T, identity *basev1.ServiceIdentity, environment *basev1.Environment, mounts []ConfigMount) string {
	t.Helper()
	ctx := context.Background()
	builder := NewBuilder(NewService())
	_, err := builder.Load(ctx, &builderv1.LoadRequest{
		Identity:     identity,
		CreationMode: &builderv1.CreationMode{Communicate: false},
	})
	require.NoError(t, err)
	builder.Settings.ConfigMounts = mounts

	destination := t.TempDir()
	response, err := builder.Deploy(ctx, &builderv1.DeploymentRequest{
		Environment: environment,
		Deployment: &builderv1.Deployment{
			Kind: &builderv1.Deployment_Kubernetes{
				Kubernetes: &builderv1.KubernetesDeployment{
					Namespace:   "codefly-test",
					Destination: destination,
					BuildContext: &builderv1.DockerBuildContext{
						DockerRepository: "registry.example.com",
						ImageDigest:      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					},
					Profile: builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_RESTRICTED_PORTABLE_V1,
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, builderv1.DeploymentStatus_SUCCESS, response.GetState().GetState())
	require.Equal(t, builderv1.KubernetesManifestValidation_STATUS_PASSED, response.GetDeployment().GetKubernetes().GetValidation().GetStaticValidation())
	return readDeploymentFile(t, destination, "base", "deployment.yaml")
}

func readDeploymentFile(t *testing.T, destination string, elements ...string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(append([]string{destination}, elements...)...))
	require.NoError(t, err)
	return string(content)
}

func requireNoDeploymentFile(t *testing.T, destination string, elements ...string) {
	t.Helper()
	_, err := os.Stat(filepath.Join(append([]string{destination}, elements...)...))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// The CLI allocates this service's http endpoint an in-cluster port and tells
// every consumer to dial it; the Service must publish that port and forward it
// to the container port declared by the agent.
func TestDeployServicePublishesAllocatedPort(t *testing.T) {
	builder, identity, environment := loadDeployTestBuilder(t)
	published := containerPort + 1
	mappings := []*basev1.NetworkMapping{httpMapping(builder, identity, "http", published)}

	service, output := deployServiceManifest(t, builder, environment, mappings)
	require.Equal(t, builderv1.KubernetesManifestValidation_STATUS_PASSED, output.GetValidation().GetStaticValidation())
	require.Contains(t, service, fmt.Sprintf("  ports:\n    - port: %d\n      targetPort: %d\n", published, containerPort))
	require.NotContains(t, service, fmt.Sprintf("port: %d\n", containerPort))
	require.NotContains(t, service, "name: http-")
}

func TestDeployServiceNamesPortsOnlyWhenMoreThanOne(t *testing.T) {
	builder, identity, environment := loadDeployTestBuilder(t)
	published := containerPort + 1
	mappings := []*basev1.NetworkMapping{
		httpMapping(builder, identity, "http", published),
		httpMapping(builder, identity, "admin", published+1),
		// Another service's endpoint and an external endpoint of this one are
		// never published by this Service.
		{
			Endpoint:  &basev1.Endpoint{Name: "http", Module: identity.Module, Service: "other", Api: standards.HTTP},
			Instances: []*basev1.NetworkInstance{containerInstance(9090)},
		},
		{
			Endpoint: &basev1.Endpoint{Name: "public", Module: identity.Module, Service: identity.Name, Api: standards.HTTP, Visibility: resources.VisibilityPublic,
				// `external` was a VISIBILITY before core v0.14.0 and is a LOCATION
				// now: the endpoint lives outside the workspace, so the system
				// allocates it no address and this Service never publishes it —
				// which is what this case is here to assert. Core refuses
				// exposure `public` beside location `external` for the same
				// reason, so the exposure is `none`.
				Location: resources.LocationExternal, Exposure: resources.ExposureNone},
			Instances: []*basev1.NetworkInstance{containerInstance(9091)},
		},
	}

	service, output := deployServiceManifest(t, builder, environment, mappings)
	require.Equal(t, builderv1.KubernetesManifestValidation_STATUS_PASSED, output.GetValidation().GetStaticValidation())
	require.Contains(t, service, fmt.Sprintf("    - name: http-%[1]d\n      port: %[1]d\n      targetPort: %[2]d\n", published, containerPort))
	require.Contains(t, service, fmt.Sprintf("    - name: http-%[1]d\n      port: %[1]d\n      targetPort: %[2]d\n", published+1, containerPort))
	require.NotContains(t, service, "9090")
	require.NotContains(t, service, "9091")
}

// With no mapping for this service's endpoint, the Service keeps publishing
// the container port, exactly as it rendered before ports were derived.
func TestDeployServiceFallsBackToContainerPortWithoutMapping(t *testing.T) {
	builder, _, environment := loadDeployTestBuilder(t)

	service, output := deployServiceManifest(t, builder, environment, nil)
	require.Equal(t, builderv1.KubernetesManifestValidation_STATUS_PASSED, output.GetValidation().GetStaticValidation())
	require.Contains(t, service, fmt.Sprintf("  ports:\n    - port: %[1]d\n      targetPort: %[1]d\n", containerPort))
}

func loadDeployTestBuilder(t *testing.T) (*Builder, *basev1.ServiceIdentity, *basev1.Environment) {
	t.Helper()
	ctx := context.Background()
	identity, environment := testIdentity(t, t.TempDir())
	environmentProto, err := environment.Proto()
	require.NoError(t, err)
	builder := NewBuilder(NewService())
	_, err = builder.Load(ctx, &builderv1.LoadRequest{
		Identity:     identity,
		CreationMode: &builderv1.CreationMode{Communicate: false},
	})
	require.NoError(t, err)
	if builder.HttpEndpoint == nil {
		builder.HttpEndpoint = &basev1.Endpoint{Name: "http", Module: identity.Module, Service: identity.Name, Api: standards.HTTP}
	}
	return builder, identity, environmentProto
}

func httpMapping(builder *Builder, identity *basev1.ServiceIdentity, name string, port uint32) *basev1.NetworkMapping {
	return &basev1.NetworkMapping{
		Endpoint: &basev1.Endpoint{
			Name:       name,
			Module:     builder.HttpEndpoint.GetModule(),
			Service:    builder.HttpEndpoint.GetService(),
			Api:        standards.HTTP,
			Visibility: resources.VisibilityPublic, Exposure: resources.ExposurePublic,
		},
		Instances: []*basev1.NetworkInstance{containerInstance(port)},
	}
}

func containerInstance(port uint32) *basev1.NetworkInstance {
	instance := resources.NewNetworkInstance("frontend.codefly-test.svc.cluster.local", uint16(port))
	instance.Access = resources.NewContainerNetworkAccess()
	return instance
}

func deployServiceManifest(t *testing.T, builder *Builder, environment *basev1.Environment, mappings []*basev1.NetworkMapping) (string, *builderv1.KubernetesDeploymentOutput) {
	t.Helper()
	destination := t.TempDir()
	response, err := builder.Deploy(context.Background(), &builderv1.DeploymentRequest{
		Environment:     environment,
		NetworkMappings: mappings,
		Deployment: &builderv1.Deployment{
			Kind: &builderv1.Deployment_Kubernetes{
				Kubernetes: &builderv1.KubernetesDeployment{
					Namespace:   "codefly-test",
					Destination: destination,
					BuildContext: &builderv1.DockerBuildContext{
						DockerRepository: "registry.example.com",
						ImageDigest:      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					},
					Profile: builderv1.KubernetesOutputProfile_KUBERNETES_OUTPUT_PROFILE_RESTRICTED_PORTABLE_V1,
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, builderv1.DeploymentStatus_SUCCESS, response.GetState().GetState(), response.GetState().GetMessage())
	return readDeploymentFile(t, destination, "base", "service.yaml"), response.GetDeployment().GetKubernetes()
}
