// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"testing"

	"github.com/netsy-dev/netsy/pkg/datafile"
)

// TestInterpolateComponentHelmReleasesMergesComponentValues checks component
// HelmReleases get the values platform-components renders into them: their
// own component values over the seeded ones, and Agent Router's trust domain
// from podplane-operator's, while components without values and
// platform-components itself are left alone.
func TestInterpolateComponentHelmReleasesMergesComponentValues(t *testing.T) {
	const (
		crdsKey        = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-cluster/gateway-api-crds"
		zotKey         = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-zot-registry/zot-registry"
		agentRouterKey = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-agent-router/agent-router"
		crds           = `{"kind":"HelmRelease","spec":{"interval":"10m"}}`
		components     = `{"kind":"HelmRelease","spec":{"values":{"platform":{"components":{}}}}}`
	)
	records := []*datafile.Record{
		{Key: []byte(crdsKey), Value: []byte(crds)},
		{Key: []byte(zotKey), Value: []byte(`{"kind":"HelmRelease","spec":{"values":{"platform":{"zotRegistry":{"logLevel":"debug"}},"zot":{"image":{"repository":"dev-registry.local/mirror/ghcr.io/project-zot/zot"}}}}}`)},
		{Key: []byte(agentRouterKey), Value: []byte(`{"kind":"HelmRelease","spec":{"values":{"platform":{"agentRouter":{"envoyProxy":{"image":"envoy"}}}}}}`)},
		{Key: []byte(platformComponentsHelmReleaseKey), Value: []byte(components)},
	}
	values := map[string]any{"platform": map[string]any{"components": map[string]any{"values": map[string]any{
		"zot-registry": map[string]any{
			"platform": map[string]any{"zotRegistry": map[string]any{"registryHostname": "dev-registry.local", "storage": map[string]any{"bucket": "dev-registry"}}},
			"zot":      map[string]any{"hostAliases": []any{map[string]any{"ip": "10.0.2.99"}}},
		},
		"podplane-operator": map[string]any{"podplane": map[string]any{"operator": map[string]any{"config": map[string]any{"cluster": map[string]any{"spiffe": map[string]any{"trustDomain": "dev.k8s.localhost"}}}}}},
	}}}}

	if err := interpolateComponentHelmReleases(records, values); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "zot values", decodeTestObject(t, records[1])["spec"].(map[string]any)["values"], map[string]any{
		"platform": map[string]any{"zotRegistry": map[string]any{"logLevel": "debug", "registryHostname": "dev-registry.local", "storage": map[string]any{"bucket": "dev-registry"}}},
		"zot":      map[string]any{"image": map[string]any{"repository": "dev-registry.local/mirror/ghcr.io/project-zot/zot"}, "hostAliases": []any{map[string]any{"ip": "10.0.2.99"}}},
	})
	assertJSON(t, "agent-router values", decodeTestObject(t, records[2])["spec"].(map[string]any)["values"], map[string]any{
		"platform": map[string]any{"agentRouter": map[string]any{"envoyProxy": map[string]any{"image": "envoy"}, "spiffeTrustDomain": "dev.k8s.localhost"}},
	})
	if got := string(records[0].Value); got != crds {
		t.Fatalf("CRDs HelmRelease = %s, want %s", got, crds)
	}
	if got := string(records[3].Value); got != components {
		t.Fatalf("platform-components = %s, want %s", got, components)
	}
}
