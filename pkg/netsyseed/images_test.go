// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"encoding/json"
	"testing"

	"github.com/netsy-dev/netsy/pkg/datafile"
	"gopkg.in/yaml.v3"
)

// TestRewriteSeedImagesPrefixesAllJSONImageFields checks container images are mirrored without changing non-JSON records.
func TestRewriteSeedImagesPrefixesAllJSONImageFields(t *testing.T) {
	records := []*datafile.Record{
		{Key: []byte("/registry/deployments/platform-flux/source-controller"), Value: []byte(`{"apiVersion":"apps/v1","kind":"Deployment","spec":{"template":{"spec":{"initContainers":[{"image":"docker.io/library/busybox:1"}],"containers":[{"image":"ghcr.io/fluxcd/source-controller:v1.5.0"}],"ephemeralContainers":[{"image":"dev-registry.local/mirror/docker.io/library/alpine:3"}]}}}}`)},
		{Key: []byte("/registry/configmaps/default/ignored"), Value: []byte(`not json`)},
	}

	if err := rewriteSeedImages(records, nil, "dev-registry.local/", "mirror"); err != nil {
		t.Fatalf("rewriteSeedImages error = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(records[0].Value, &got); err != nil {
		t.Fatalf("unmarshal rewritten record: %v", err)
	}
	podSpec := got["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if image := containerImage(t, podSpec, "initContainers", 0); image != "dev-registry.local/mirror/docker.io/library/busybox:1" {
		t.Fatalf("init image = %q, want mirrored", image)
	}
	if image := containerImage(t, podSpec, "containers", 0); image != "dev-registry.local/mirror/ghcr.io/fluxcd/source-controller:v1.5.0" {
		t.Fatalf("container image = %q, want mirrored", image)
	}
	if image := containerImage(t, podSpec, "ephemeralContainers", 0); image != "dev-registry.local/mirror/docker.io/library/alpine:3" {
		t.Fatalf("ephemeral image = %q, want already-mirrored image unchanged", image)
	}
	if string(records[1].Value) != `not json` {
		t.Fatalf("non-JSON record changed: %s", records[1].Value)
	}
}

// TestImageMirrorRewriteRef checks the mirror serves only references that
// name an upstream registry, which are the ones seedgen unmirrors, and keeps
// mirrored references as they are.
func TestImageMirrorRewriteRef(t *testing.T) {
	mirror := newImageMirror("dev-registry.local/", "/mirror/")
	for ref, want := range map[string]string{
		"ghcr.io/podplane/operator:v1":                 "dev-registry.local/mirror/ghcr.io/podplane/operator:v1",
		"localhost:5000/team/app":                      "dev-registry.local/mirror/localhost:5000/team/app",
		"localhost/team/app":                           "dev-registry.local/mirror/localhost/team/app",
		"registry.k8s.io/":                             "dev-registry.local/mirror/registry.k8s.io/",
		"quay.io":                                      "dev-registry.local/mirror/quay.io",
		"dev-registry.local/mirror/docker.io/alpine:3": "dev-registry.local/mirror/docker.io/alpine:3",
		"openbao/openbao":                              "openbao/openbao",
		"alpine:3":                                     "alpine:3",
		"localhost:5000":                               "localhost:5000",
		"":                                             "",
	} {
		if got := mirror.rewriteRef(ref); got != want {
			t.Errorf("rewriteRef(%q) = %q, want %q", ref, got, want)
		}
	}
}

// TestImageMirrorRewriteFields checks the mirror rewrites only the named
// fields, at any depth, and reports a second pass as unchanged.
func TestImageMirrorRewriteFields(t *testing.T) {
	obj := map[string]any{
		"image": "docker.io/library/top-level:1",
		"spec": map[string]any{
			"containers": []any{
				map[string]any{"image": "ghcr.io/example/app:v1"},
				map[string]any{"image": ""},
			},
			"notImage": "ghcr.io/example/ignored:v1",
		},
	}
	mirror := imageMirror("dev-registry.local/mirror")

	if !mirror.rewriteFields(obj, "image") {
		t.Fatal("rewriteFields reported no changes")
	}
	assertJSON(t, "rewritten object", obj, map[string]any{
		"image": "dev-registry.local/mirror/docker.io/library/top-level:1",
		"spec": map[string]any{
			"containers": []any{
				map[string]any{"image": "dev-registry.local/mirror/ghcr.io/example/app:v1"},
				map[string]any{"image": ""},
			},
			"notImage": "ghcr.io/example/ignored:v1",
		},
	})
	if mirror.rewriteFields(obj, "image") {
		t.Fatal("rewriteFields changed already mirrored images")
	}
}

// TestRewriteSeedImagesMirrorsComponentChartValues checks component
// HelmReleases mirror the repository and registry values platform-components
// mirrors, so helm-controller does not roll their workloads to upstream images
// before platform-components re-renders them, while platform-components'
// own values, which users supply, keep theirs.
func TestRewriteSeedImagesMirrorsComponentChartValues(t *testing.T) {
	const (
		openbaoKey = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-secrets-store-csi-provider-openbao/secrets-store-csi-provider-openbao"
		userValues = `{"apiVersion":"helm.toolkit.fluxcd.io/v2","kind":"HelmRelease","metadata":{"name":"platform-components"},"spec":{"values":{"platform":{"components":{"values":{"app":{"image":{"repository":"ghcr.io/team/app"}}}}}}}`
	)
	records := []*datafile.Record{
		{Key: []byte(openbaoKey), Value: []byte(`{"apiVersion":"helm.toolkit.fluxcd.io/v2","kind":"HelmRelease","spec":{"values":{"openbao":{"csi":{"image":{"registry":"quay.io","repository":"openbao/openbao-csi-provider"}}},"lvm":{"image":{"registry":"registry.k8s.io/"}},"operator":{"image":{"repository":"ghcr.io/podplane/operator","tag":"v0.16.0"}},"mirrored":{"image":{"repository":"dev-registry.local/mirror/ghcr.io/project-zot/zot"}}}}}`)},
		{Key: []byte(platformComponentsHelmReleaseKey), Value: []byte(userValues)},
	}

	if err := rewriteSeedImages(records, nil, "dev-registry.local", "mirror"); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "openbao values", decodeTestObject(t, records[0])["spec"].(map[string]any)["values"], map[string]any{
		"openbao":  map[string]any{"csi": map[string]any{"image": map[string]any{"registry": "dev-registry.local/mirror/quay.io", "repository": "openbao/openbao-csi-provider"}}},
		"lvm":      map[string]any{"image": map[string]any{"registry": "dev-registry.local/mirror/registry.k8s.io/"}},
		"operator": map[string]any{"image": map[string]any{"repository": "dev-registry.local/mirror/ghcr.io/podplane/operator", "tag": "v0.16.0"}},
		"mirrored": map[string]any{"image": map[string]any{"repository": "dev-registry.local/mirror/ghcr.io/project-zot/zot"}},
	})
	if got := string(records[1].Value); got != userValues {
		t.Fatalf("platform-components = %s, want %s", got, userValues)
	}
}

// TestRewriteSeedImagesMirrorsEnvoyGatewayConfig checks Envoy Gateway, which
// reads its config once at startup, gets the images platform-components
// mirrors from the mirror, and keeps the ones it does not upstream.
func TestRewriteSeedImagesMirrorsEnvoyGatewayConfig(t *testing.T) {
	const config = "envoyProxy:\n  provider:\n    kubernetes:\n      envoyDeployment:\n        container:\n          image: docker.io/envoyproxy/envoy:distroless-v1.39.1\nprovider:\n  kubernetes:\n    rateLimitDeployment:\n      container:\n        image: docker.io/envoyproxy/ratelimit:0482748e\n    shutdownManager:\n      image: docker.io/envoyproxy/gateway:v1.9.2\n  type: Kubernetes\n"
	value, err := json.Marshal(map[string]any{"kind": "ConfigMap", "data": map[string]any{"envoy-gateway.yaml": config}})
	if err != nil {
		t.Fatal(err)
	}
	records := []*datafile.Record{{Key: []byte("/registry/configmaps/platform-agent-router/envoy-gateway-config"), Value: value}}

	if err := rewriteSeedImages(records, nil, "dev-registry.local", "mirror"); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal([]byte(decodeTestObject(t, records[0])["data"].(map[string]any)["envoy-gateway.yaml"].(string)), &got); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "Envoy Gateway config", got, map[string]any{
		"envoyProxy": map[string]any{"provider": map[string]any{"kubernetes": map[string]any{"envoyDeployment": map[string]any{"container": map[string]any{
			"image": "dev-registry.local/mirror/docker.io/envoyproxy/envoy:distroless-v1.39.1",
		}}}}},
		"provider": map[string]any{
			"kubernetes": map[string]any{
				"rateLimitDeployment": map[string]any{"container": map[string]any{"image": "docker.io/envoyproxy/ratelimit:0482748e"}},
				"shutdownManager":     map[string]any{"image": "dev-registry.local/mirror/docker.io/envoyproxy/gateway:v1.9.2"},
			},
			"type": "Kubernetes",
		},
	})
}
