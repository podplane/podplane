// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/netsy-dev/netsy/pkg/datafile"
)

// interpolateComponentHelmReleases merges each component's values from
// componentValues, the platform-components values, into the component's seeded
// HelmRelease, as platform-components does when it renders it. Seeds omit the
// captured cluster's settings from these HelmReleases, and helm-controller may
// reconcile them before platform-components re-renders them, so without this
// it could install or upgrade components without the target cluster's
// settings. Run it after rewriteSeedImages: platform-components gives
// component values precedence over its own image mirror values.
func interpolateComponentHelmReleases(records []*datafile.Record, componentValues map[string]any) error {
	for _, record := range records {
		key := string(record.Key)
		if !isComponentHelmRelease(key) {
			continue
		}
		// Components name their HelmRelease after themselves.
		values, err := componentHelmReleaseValues(componentValues, path.Base(key))
		if err != nil {
			return err
		}
		if len(values) == 0 {
			continue
		}
		err = rewriteRecord(record, func(helmRelease map[string]any) error {
			deepMerge(ensureMap(ensureMap(helmRelease, "spec"), "values"), values)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// isComponentHelmRelease reports whether key stores the HelmRelease of a
// component, which platform-components renders, rather than
// platform-components' own.
func isComponentHelmRelease(key string) bool {
	return strings.HasPrefix(key, helmReleasePrefix) && key != platformComponentsHelmReleaseKey
}

// componentHelmReleaseValues returns a copy of the values platform-components
// passes to the named component's chart from componentValues, including the
// values platform-components derives for it.
func componentHelmReleaseValues(componentValues map[string]any, name string) (map[string]any, error) {
	values := map[string]any{}
	if chartValues := componentChartValues(componentValues, name); chartValues != nil {
		encoded, err := json.Marshal(chartValues)
		if err != nil {
			return nil, fmt.Errorf("encode %s component values: %w", name, err)
		}
		if err := json.Unmarshal(encoded, &values); err != nil {
			return nil, fmt.Errorf("copy %s component values: %w", name, err)
		}
	}
	if name == "agent-router" {
		setAgentRouterTrustDomain(values, componentValues)
	}
	return values, nil
}

// setAgentRouterTrustDomain defaults the SPIFFE trust domain in agent-router's
// values to podplane-operator's, which Agent Router's client certificate SAN
// matchers use unless its values set one.
func setAgentRouterTrustDomain(values, componentValues map[string]any) {
	spiffe := lookupMap(componentChartValues(componentValues, "podplane-operator"), "podplane", "operator", "config", "cluster", "spiffe")
	trustDomain := stringValue(spiffe["trustDomain"])
	if trustDomain == "" || stringValue(lookupMap(values, "platform", "agentRouter")["spiffeTrustDomain"]) != "" {
		return
	}
	ensureMap(ensureMap(values, "platform"), "agentRouter")["spiffeTrustDomain"] = trustDomain
}
