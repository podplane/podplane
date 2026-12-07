// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/netsy-dev/netsy/pkg/datafile"
	"gopkg.in/yaml.v3"

	"github.com/podplane/podplane/internal/clusterconfig"
)

// envoyGatewayImageOwners are the objects in Envoy Gateway's config file whose
// image gateway-helm renders from the global.images values platform-components
// mirrors. Envoy Gateway reads the file only at startup.
var envoyGatewayImageOwners = [][]string{
	{"envoyProxy", "provider", "kubernetes", "envoyDeployment", "container"},
	{"provider", "kubernetes", "shutdownManager"},
}

// rewriteSeedImages serves the seed's images from the component image mirror
// at mirrorHostname under mirrorPrefix, as platform-components does when it
// renders component HelmReleases. Seedgen resets mirrored references to their
// upstream form, so this mirrors the image fields of componentValues and of
// every JSON record, the repository and registry fields of component
// HelmRelease values, and the images in Envoy Gateway's config files.
func rewriteSeedImages(records []*datafile.Record, componentValues map[string]any, mirrorHostname, mirrorPrefix string) error {
	if mirrorHostname == "" {
		return nil
	}
	mirror := newImageMirror(mirrorHostname, mirrorPrefix)
	mirror.rewriteFields(componentValues, "image")
	for _, record := range records {
		if err := mirror.rewriteRecord(record); err != nil {
			return err
		}
	}
	return nil
}

// imageMirror is the base of a component image mirror, <hostname>/<prefix>.
// It serves each upstream image at <base>/<upstream reference>, keeping the
// upstream registry host in the path.
type imageMirror string

// newImageMirror returns the mirror at hostname under the path prefix.
func newImageMirror(hostname, prefix string) imageMirror {
	base := strings.TrimSuffix(hostname, "/")
	if prefix = clusterconfig.CleanRegistryMirrorPrefix(prefix); prefix != "" {
		base += "/" + prefix
	}
	return imageMirror(base)
}

// rewriteRef returns the mirrored form of ref when it names an upstream
// registry, and ref otherwise, including when it is already mirrored. It is the
// inverse of seedgen's UnmirrorImageRef.
func (mirror imageMirror) rewriteRef(ref string) string {
	if !hasRegistryHost(ref) || strings.HasPrefix(ref, string(mirror)+"/") {
		return ref
	}
	return string(mirror) + "/" + ref
}

// rewriteFields mirrors the references in the string fields named fields in
// value and everything nested in it, reporting whether any changed.
func (mirror imageMirror) rewriteFields(value any, fields ...string) bool {
	var changed bool
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if ref, ok := child.(string); ok && slices.Contains(fields, key) {
				if mirrored := mirror.rewriteRef(ref); mirrored != ref {
					v[key] = mirrored
					changed = true
				}
				continue
			}
			changed = mirror.rewriteFields(child, fields...) || changed
		}
	case []any:
		for _, child := range v {
			changed = mirror.rewriteFields(child, fields...) || changed
		}
	}
	return changed
}

// rewriteRecord mirrors the images in a JSON seed record, re-encoding it only
// when one changed. Records that are not JSON objects are left alone.
func (mirror imageMirror) rewriteRecord(record *datafile.Record) error {
	var obj map[string]any
	if json.Unmarshal(record.Value, &obj) != nil {
		return nil
	}
	changed, err := mirror.rewriteObject(string(record.Key), obj)
	if err != nil {
		return fmt.Errorf("rewrite seed record %s: %w", record.Key, err)
	}
	if !changed {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return fmt.Errorf("encode image-rewritten seed record %s: %w", record.Key, err)
	}
	record.Value = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return nil
}

// rewriteObject mirrors the images in obj, the object stored at key,
// reporting whether any changed.
func (mirror imageMirror) rewriteObject(key string, obj map[string]any) (bool, error) {
	changed := mirror.rewriteFields(obj, "image")
	switch {
	case isComponentHelmRelease(key):
		// Component charts can take an image's registry and repository
		// separately. platform-components mirrors these in the values it
		// renders for each component, but not in its own, user-supplied values.
		changed = mirror.rewriteFields(lookupMap(obj, "spec")["values"], "repository", "registry") || changed
	case strings.HasPrefix(key, "/registry/configmaps/") && strings.HasSuffix(key, "/envoy-gateway-config"):
		mirrored, err := mirror.rewriteEnvoyGatewayConfig(obj)
		if err != nil {
			return false, err
		}
		changed = mirrored || changed
	}
	return changed, nil
}

// rewriteEnvoyGatewayConfig mirrors the images platform-components mirrors in
// an Envoy Gateway config ConfigMap, reporting whether any changed.
func (mirror imageMirror) rewriteEnvoyGatewayConfig(configMap map[string]any) (bool, error) {
	data := lookupMap(configMap, "data")
	document, ok := data["envoy-gateway.yaml"].(string)
	if !ok {
		return false, nil
	}
	var config map[string]any
	if err := yaml.Unmarshal([]byte(document), &config); err != nil {
		return false, fmt.Errorf("decode Envoy Gateway config: %w", err)
	}
	var changed bool
	for _, path := range envoyGatewayImageOwners {
		owner := lookupMap(config, path...)
		image := stringValue(owner["image"])
		if mirrored := mirror.rewriteRef(image); mirrored != image {
			owner["image"] = mirrored
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(config); err != nil {
		return false, fmt.Errorf("encode Envoy Gateway config: %w", err)
	}
	data["envoy-gateway.yaml"] = buf.String()
	return true, nil
}

// hasRegistryHost reports whether ref names an upstream registry: a reference
// that starts with a registry host, such as quay.io/cilium/cilium or
// registry.k8s.io/, or a bare registry host, such as quay.io, which charts
// that take the registry separately use. platform-components mirrors only
// these, and seedgen unmirrors only these, so Docker Hub-style repositories
// such as openbao/openbao, which those charts pair with a registry field, and
// tagged names such as alpine:3 stay as they are.
func hasRegistryHost(ref string) bool {
	host, _, hasPath := strings.Cut(ref, "/")
	if !hasPath {
		return strings.Contains(host, ".") && !strings.Contains(host, ":")
	}
	return strings.ContainsAny(host, ".:") || host == "localhost"
}
