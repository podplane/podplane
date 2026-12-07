// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"

	"github.com/netsy-dev/netsy/pkg/datafile"
	"github.com/podplane/podplane/internal/clusterconfig"
	"gopkg.in/yaml.v3"
)

const (
	podplaneComponentsGitKey         = "/registry/source.toolkit.fluxcd.io/gitrepositories/platform-components/podplane-components"
	platformComponentsHelmReleaseKey = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-components/platform-components"
	apiServiceKey                    = "/registry/services/specs/default/kubernetes"
	coreDNSServiceKey                = "/registry/services/specs/platform-coredns/platform-coredns"
	serviceCIDRKey                   = "/registry/servicecidrs/kubernetes"
	coreDNSHelmReleaseKey            = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-coredns/coredns"
	ciliumHelmReleaseKey             = "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-cilium/cilium"
)

// SnapshotOptions supplies a seed, cluster config, and ordered values overrides for snapshot rendering.
type SnapshotOptions struct {
	Context           context.Context
	ClusterConfigPath string
	SeedPath          string
	// NodeIngressCertificate selects node-local ingress delivery for local clusters.
	// Tunnel configurations always use node-local delivery.
	NodeIngressCertificate bool
	// ValuesContent is YAML or JSON that overrides derived defaults before ValuesFile.
	ValuesContent []byte
	// ValuesFile is a YAML or JSON file applied last.
	ValuesFile string
}

// WriteSnapshot seeds a Netsy snapshot with platform-components values derived
// from the cluster config interpolated into the seed file.
func WriteSnapshot(w io.Writer, opts SnapshotOptions) error {
	seed, err := Prepare(opts)
	if err != nil {
		return err
	}
	return seed.WriteSnapshot(w)
}

// PreparedSeed contains the records and merged component values for a new cluster.
// ComponentValues is the platform-components Helm values JSON after all overrides.
type PreparedSeed struct {
	ComponentValues json.RawMessage
	records         []*datafile.Record
	clusterID       string
}

// WriteSnapshot encodes the prepared records to the supplied writer.
func (s *PreparedSeed) WriteSnapshot(w io.Writer) error {
	if err := datafile.WriteSnapshot(w, s.records, s.clusterID); err != nil {
		return fmt.Errorf("write Netsy snapshot: %w", err)
	}
	return nil
}

// Prepare applies cluster configuration and Helm overrides once, without writing
// or publishing a snapshot.
func Prepare(opts SnapshotOptions) (*PreparedSeed, error) {
	if opts.SeedPath == "" {
		return nil, fmt.Errorf("seed path is required")
	}
	cluster, err := clusterconfig.Load(opts.ClusterConfigPath)
	if err != nil {
		return nil, err
	}
	nodeCertificate := opts.NodeIngressCertificate || cluster.Cluster.Tunnel != nil
	values, err := buildPlatformComponentsValues(cluster, nodeCertificate)
	if err != nil {
		return nil, err
	}
	if err := mergeValuesContent(values, opts.ValuesContent, "values content"); err != nil {
		return nil, err
	}
	if err := mergeValuesFile(values, opts.ValuesFile); err != nil {
		return nil, err
	}
	if nodeCertificate {
		applyNodeCertificateValues(values)
	}
	seedData, err := loadSeedFile(opts.Context, opts.SeedPath)
	if err != nil {
		return nil, err
	}
	records, err := datafile.ReadSnapshot(bytes.NewReader(seedData))
	if err != nil {
		return nil, fmt.Errorf("read Podplane seed file: %w", err)
	}
	if nodeCertificate {
		if err := disableSeedIngressCertificates(records); err != nil {
			return nil, err
		}
	}
	if cluster.Cluster.IPMode != "" || len(cluster.Cluster.Kubernetes.ServiceCIDR) > 0 {
		network, err := clusterconfig.ServiceNetworkFromCIDRs(cluster.Cluster.ServiceCIDRs())
		if err != nil {
			return nil, err
		}
		records, err = interpolateKubernetes(records, network)
		if err != nil {
			return nil, err
		}
		if err := applyNetworkValues(values, network); err != nil {
			return nil, err
		}
	}
	componentValues, err := interpolatePlatformComponents(records, values)
	if err != nil {
		return nil, err
	}
	records, err = interpolateSecretsProviders(records, cluster)
	if err != nil {
		return nil, err
	}
	records, err = interpolateEnvoyIngress(records, cluster, nodeCertificate)
	if err != nil {
		return nil, err
	}
	if err := interpolateComponentsSource(records, cluster.Cluster.Components.Source); err != nil {
		return nil, err
	}
	if cluster.Cluster.Components.Registry != nil && cluster.Cluster.Components.Registry.Mirror.Enabled {
		if err := rewriteSeedImages(records, componentValues, cluster.Cluster.RegistryMirrorHostname(), cluster.Cluster.RegistryMirrorPrefix()); err != nil {
			return nil, err
		}
	}
	// Filtering and appending records must leave a fresh bootstrap history with
	// contiguous revisions starting at 1, not the captured cluster's revisions.
	for i, record := range records {
		record.Revision = int64(i + 1)
		record.CreateRevision = record.Revision
		record.PrevRevision = 0
	}
	rawValues, err := json.Marshal(componentValues)
	if err != nil {
		return nil, fmt.Errorf("encode platform-components values: %w", err)
	}
	return &PreparedSeed{ComponentValues: rawValues, records: records, clusterID: cluster.Cluster.ID}, nil
}

// disableSeedIngressCertificates removes captured issuer settings before the
// operator can start, including settings later reconciled by its Helm release.
func disableSeedIngressCertificates(records []*datafile.Record) error {
	for _, record := range records {
		key := string(record.Key)
		if key != "/registry/configmaps/platform-podplane-operator/platform-podplane-operator-config" &&
			key != "/registry/helm.toolkit.fluxcd.io/helmreleases/platform-podplane-operator/podplane-operator" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(record.Value, &obj); err != nil {
			return fmt.Errorf("decode operator seed record %s: %w", key, err)
		}
		if stringValue(obj["kind"]) == "ConfigMap" {
			data := ensureMap(obj, "data")
			var config map[string]any
			if err := json.Unmarshal([]byte(stringValue(data["config.json"])), &config); err != nil {
				return fmt.Errorf("decode seeded operator config: %w", err)
			}
			delete(config, "ingress_certificates")
			contents, err := json.Marshal(config)
			if err != nil {
				return err
			}
			data["config.json"] = string(contents)
		} else {
			config := obj
			for _, field := range []string{"spec", "values", "podplane", "operator", "config"} {
				config = ensureMap(config, field)
			}
			config["ingressCertificates"] = nil
		}
		encoded, err := json.Marshal(obj)
		if err != nil {
			return err
		}
		record.Value = encoded
	}
	return nil
}

// interpolateKubernetes rewrites Kubernetes service-network records.
func interpolateKubernetes(records []*datafile.Record, network clusterconfig.ServiceNetwork) ([]*datafile.Record, error) {
	out := records
	desiredAllocations := map[string]map[string]netip.Addr{}
	foundCIDR := false
	for _, record := range out {
		key := string(record.Key)
		owned := key == serviceCIDRKey || strings.HasPrefix(key, "/registry/services/specs/") ||
			key == coreDNSHelmReleaseKey || key == ciliumHelmReleaseKey
		if !owned {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(record.Value, &obj); err != nil {
			return nil, fmt.Errorf("decode seed record %s: %w", key, err)
		}
		changed := false
		switch {
		case key == serviceCIDRKey:
			if stringValue(obj["kind"]) != "ServiceCIDR" {
				return nil, fmt.Errorf("record at %s is not a ServiceCIDR", key)
			}
			spec, err := mapField(obj, "spec", key)
			if err != nil {
				return nil, err
			}
			spec["cidrs"] = network.CIDRs
			foundCIDR, changed = true, true
		case strings.HasPrefix(key, "/registry/services/specs/"):
			if stringValue(obj["kind"]) != "Service" {
				return nil, fmt.Errorf("record at %s is not a Service", key)
			}
			spec, err := mapField(obj, "spec", key)
			if err != nil {
				return nil, err
			}
			var ips []netip.Addr
			switch key {
			case apiServiceKey:
				ips = network.API
			case coreDNSServiceKey:
				ips = network.CoreDNS
			default:
				ips, err = remapSeededServiceIPs(spec, network, key)
				if err != nil {
					return nil, err
				}
			}
			if len(ips) > 0 {
				policy := stringValue(spec["ipFamilyPolicy"])
				if len(ips) == 1 {
					policy = "SingleStack"
				} else if policy == "" || policy == "SingleStack" {
					policy = "PreferDualStack"
				}
				setServiceIPs(spec, ips, policy)
				allocations := make(map[string]netip.Addr, len(ips))
				for _, ip := range ips {
					allocations[ipFamily(ip)] = ip
				}
				desiredAllocations[strings.TrimPrefix(key, "/registry/services/specs/")] = allocations
				changed = true
			}
		case key == ciliumHelmReleaseKey:
			values := ensureMap(ensureMap(obj, "spec"), "values")
			setCiliumNetwork(ensureMap(values, "cilium"), network)
			changed = true
		case key == coreDNSHelmReleaseKey:
			spec, err := mapField(obj, "spec", key)
			if err != nil {
				return nil, err
			}
			values, err := mapField(spec, "values", key+" spec")
			if err != nil {
				return nil, err
			}
			coredns, err := mapField(values, "coredns", key+" values")
			if err != nil {
				return nil, err
			}
			service, err := mapField(coredns, "service", key+" coredns values")
			if err != nil {
				return nil, err
			}
			setServiceIPs(service, network.CoreDNS, serviceFamilyPolicy(network.CoreDNS))
			changed = true
		}
		if changed {
			encoded, err := json.Marshal(obj)
			if err != nil {
				return nil, fmt.Errorf("encode %s: %w", key, err)
			}
			record.Value = encoded
		}
	}
	if !foundCIDR {
		return nil, fmt.Errorf("podplane seed file does not contain a ServiceCIDR record")
	}
	filtered := out[:0]
	for _, record := range out {
		if !strings.HasPrefix(string(record.Key), "/registry/ipaddresses/") {
			filtered = append(filtered, record)
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(record.Value, &obj); err != nil {
			return nil, fmt.Errorf("decode seed record %s: %w", record.Key, err)
		}
		parent, err := ipAddressParent(obj, string(record.Key))
		if err != nil {
			return nil, err
		}
		desired, managed := desiredAllocations[parent]
		if !managed {
			filtered = append(filtered, record)
			continue
		}
		metadata, err := mapField(obj, "metadata", string(record.Key))
		if err != nil {
			return nil, err
		}
		labels, err := mapField(metadata, "labels", string(record.Key)+" metadata")
		if err != nil {
			return nil, err
		}
		family := stringValue(labels["ipaddress.kubernetes.io/ip-family"])
		ip, keep := desired[family]
		if !keep {
			continue
		}
		delete(desired, family)
		metadata["name"] = ip.String()
		labels["ipaddress.kubernetes.io/ip-family"] = ipFamily(ip)
		record.Key = []byte("/registry/ipaddresses/" + ip.String())
		encoded, err := json.Marshal(obj)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", record.Key, err)
		}
		record.Value = encoded
		filtered = append(filtered, record)
	}
	return filtered, nil
}

// remapSeededServiceIPs maps seeded service addresses to the same offsets in network.
func remapSeededServiceIPs(spec map[string]any, network clusterconfig.ServiceNetwork, key string) ([]netip.Addr, error) {
	if spec["clusterIP"] == "None" || spec["type"] == "ExternalName" {
		return nil, nil
	}
	values, ok := spec["clusterIPs"].([]any)
	if !ok {
		return nil, fmt.Errorf("record at %s has malformed spec.clusterIPs", key)
	}
	offsets := map[bool]int{}
	firstOffset := 0
	for _, value := range values {
		ip, err := netip.ParseAddr(stringValue(value))
		if err != nil {
			return nil, fmt.Errorf("record at %s has invalid cluster IP %q", key, value)
		}
		defaultCIDR := "fdc6::/108"
		if ip.Is4() {
			defaultCIDR = "198.18.0.0/15"
		}
		defaultPrefix := netip.MustParsePrefix(defaultCIDR)
		if !defaultPrefix.Contains(ip) {
			return nil, fmt.Errorf("seeded Service %s IP %s is outside the default service CIDR %s", key, ip, defaultCIDR)
		}
		offset := 0
		for candidate := defaultPrefix.Addr(); candidate != ip; candidate = candidate.Next() {
			offset++
		}
		if len(offsets) == 0 {
			firstOffset = offset
		}
		offsets[ip.Is4()] = offset
	}
	var out []netip.Addr
	for _, cidr := range network.CIDRs {
		prefix := netip.MustParsePrefix(cidr)
		offset, found := offsets[prefix.Addr().Is4()]
		if !found {
			if len(network.CIDRs) != 1 || len(offsets) == 0 {
				continue
			}
			// A single-stack cluster must also convert Services seeded in the other family.
			offset = firstOffset
		}
		mapped := prefix.Addr()
		for range offset {
			mapped = mapped.Next()
		}
		if !prefix.Contains(mapped) {
			return nil, fmt.Errorf("seeded Service %s offset +%d does not fit service CIDR %s", key, offset, cidr)
		}
		out = append(out, mapped)
	}
	return out, nil
}

// setServiceIPs sets the Kubernetes Service address and family fields in spec.
func setServiceIPs(spec map[string]any, ips []netip.Addr, policy string) {
	values, families := make([]any, len(ips)), make([]any, len(ips))
	for i, ip := range ips {
		values[i] = ip.String()
		families[i] = ipFamily(ip)
	}
	spec["clusterIP"] = values[0]
	spec["clusterIPs"] = values
	spec["ipFamilies"] = families
	spec["ipFamilyPolicy"] = policy
}

// ipFamily returns the Kubernetes name for the address family of ip.
func ipFamily(ip netip.Addr) string {
	if ip.Is4() {
		return "IPv4"
	}
	return "IPv6"
}

// ipAddressParent returns the namespace/name identity referenced by an IPAddress record.
func ipAddressParent(obj map[string]any, key string) (string, error) {
	spec, err := mapField(obj, "spec", key)
	if err != nil {
		return "", err
	}
	parent, err := mapField(spec, "parentRef", key+" spec")
	if err != nil {
		return "", err
	}
	return stringValue(parent["namespace"]) + "/" + stringValue(parent["name"]), nil
}

// applyNetworkValues updates network settings in platform-components values.
func applyNetworkValues(values map[string]any, network clusterconfig.ServiceNetwork) error {
	platform, err := mapField(values, "platform", "platform-components values")
	if err != nil {
		return err
	}
	components, err := mapField(platform, "components", "platform values")
	if err != nil {
		return err
	}
	componentValues, err := mapField(components, "values", "platform.components")
	if err != nil {
		return err
	}
	setCiliumNetwork(ensureMap(ensureMap(componentValues, "cilium"), "cilium"), network)
	coredns, err := mapField(componentValues, "coredns", "platform.components.values")
	if err != nil {
		return err
	}
	corednsValues, err := mapField(coredns, "coredns", "coredns component values")
	if err != nil {
		return err
	}
	service, err := mapField(corednsValues, "service", "coredns values")
	if err != nil {
		return err
	}
	setServiceIPs(service, network.CoreDNS, serviceFamilyPolicy(network.CoreDNS))
	return nil
}

// setCiliumNetwork matches Cilium's address families and tunnel transport to the cluster.
func setCiliumNetwork(values map[string]any, network clusterconfig.ServiceNetwork) {
	ipv4, ipv6 := false, false
	for _, ip := range network.API {
		ipv4, ipv6 = ipv4 || ip.Is4(), ipv6 || ip.Is6()
	}
	ensureMap(values, "ipv4")["enabled"] = ipv4
	ensureMap(values, "ipv6")["enabled"] = ipv6
	if !ipv4 {
		values["underlayProtocol"] = "ipv6"
	} else {
		values["underlayProtocol"] = "ipv4"
	}
}

// serviceFamilyPolicy returns the Kubernetes family policy appropriate for ips.
func serviceFamilyPolicy(ips []netip.Addr) string {
	if len(ips) == 1 {
		return "SingleStack"
	}
	return "PreferDualStack"
}

// mergeValuesFile merges a YAML/JSON values file over dst.
func mergeValuesFile(dst map[string]any, path string) error {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read values file %s: %w", path, err)
	}
	return mergeValuesContent(dst, data, "values file "+path)
}

// mergeValuesContent decodes YAML or JSON values and merges them over dst.
func mergeValuesContent(dst map[string]any, data []byte, source string) error {
	if len(data) == 0 {
		return nil
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return fmt.Errorf("decode %s: %w", source, err)
	}
	if values != nil {
		deepMerge(dst, values)
	}
	return nil
}

// loadSeedFile returns the Podplane seed file from a local path or URL.
func loadSeedFile(ctx context.Context, seed string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := url.Parse(seed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		data, err := os.ReadFile(seed)
		if err != nil {
			return nil, fmt.Errorf("read Podplane seed file %s: %w", seed, err)
		}
		return data, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, seed, nil)
	if err != nil {
		return nil, fmt.Errorf("download Podplane seed file %s: %w", seed, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download Podplane seed file %s: %w", seed, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download Podplane seed file %s: HTTP %s", seed, resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read Podplane seed file response: %w", err)
	}
	return data, nil
}

// interpolatePlatformComponents merges derived platform-components values into
// the platform-components HelmRelease record in a Netsy snapshot.
func interpolatePlatformComponents(records []*datafile.Record, values map[string]any) (map[string]any, error) {
	for i := range records {
		if string(records[i].Key) != platformComponentsHelmReleaseKey {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(records[i].Value, &obj); err != nil {
			return nil, fmt.Errorf("decode platform-components HelmRelease at %s: %w", platformComponentsHelmReleaseKey, err)
		}
		if obj["kind"] != "HelmRelease" || !strings.HasPrefix(stringValue(obj["apiVersion"]), "helm.toolkit.fluxcd.io/") {
			return nil, fmt.Errorf("record at %s is not a Flux HelmRelease", platformComponentsHelmReleaseKey)
		}
		metadata, _ := obj["metadata"].(map[string]any)
		if metadata["name"] != "platform-components" {
			return nil, fmt.Errorf("record at %s is not the platform-components HelmRelease", platformComponentsHelmReleaseKey)
		}
		if namespace := stringValue(metadata["namespace"]); namespace != "" && namespace != "platform-components" {
			return nil, fmt.Errorf("record at %s is in namespace %q, want platform-components", platformComponentsHelmReleaseKey, namespace)
		}
		spec := ensureMap(obj, "spec")
		specValues := ensureMap(spec, "values")
		deepMerge(specValues, values)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(obj); err != nil {
			return nil, fmt.Errorf("encode platform-components HelmRelease: %w", err)
		}
		records[i].Value = buf.Bytes()
		return specValues, nil
	}
	return nil, fmt.Errorf("podplane seed file does not contain the platform-components HelmRelease at %s", platformComponentsHelmReleaseKey)
}

// rewriteSeedImages prefixes JSON image fields with the configured registry
// mirror host and path prefix. Seedgen is responsible for normalizing image
// references before Podplane receives the seed.
func rewriteSeedImages(records []*datafile.Record, componentValues map[string]any, mirrorHostname, mirrorPrefix string) error {
	mirrorBaseURL := strings.TrimSuffix(mirrorHostname, "/")
	if mirrorBaseURL == "" {
		return nil
	}
	mirrorPrefix = strings.Trim(strings.TrimSpace(mirrorPrefix), "/")
	if mirrorPrefix != "" {
		mirrorBaseURL += "/" + mirrorPrefix
	}
	rewriteImageFields(componentValues, mirrorBaseURL)
	for i := range records {
		var obj any
		if err := json.Unmarshal(records[i].Value, &obj); err != nil {
			continue
		}
		if !rewriteImageFields(obj, mirrorBaseURL) {
			continue
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(obj); err != nil {
			return fmt.Errorf("encode image-rewritten seed record %s: %w", records[i].Key, err)
		}
		records[i].Value = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	}
	return nil
}

// rewriteImageFields recursively prefixes string fields named image with the
// configured mirror base url.
func rewriteImageFields(value any, mirrorBaseURL string) bool {
	var changed bool
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if key == "image" {
				image, ok := child.(string)
				if ok && image != "" && !strings.HasPrefix(image, mirrorBaseURL+"/") {
					v[key] = mirrorBaseURL + "/" + image
					changed = true
				}
				continue
			}
			if rewriteImageFields(child, mirrorBaseURL) {
				changed = true
			}
		}
	case []any:
		for _, child := range v {
			if rewriteImageFields(child, mirrorBaseURL) {
				changed = true
			}
		}
	}
	return changed
}

// interpolateComponentsSource updates the bootstrap GitRepository used by Flux
// to source the platform-components chart and child component HelmReleases.
func interpolateComponentsSource(records []*datafile.Record, source *clusterconfig.ComponentsSource) error {
	if source == nil || source.URL == "" {
		return nil
	}
	for i := range records {
		if string(records[i].Key) != podplaneComponentsGitKey {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(records[i].Value, &obj); err != nil {
			return fmt.Errorf("decode podplane-components GitRepository at %s: %w", podplaneComponentsGitKey, err)
		}
		if obj["kind"] != "GitRepository" || !strings.HasPrefix(stringValue(obj["apiVersion"]), "source.toolkit.fluxcd.io/") {
			return fmt.Errorf("record at %s is not a Flux GitRepository", podplaneComponentsGitKey)
		}
		metadata, _ := obj["metadata"].(map[string]any)
		if metadata["name"] != "podplane-components" {
			return fmt.Errorf("record at %s is not the podplane-components GitRepository", podplaneComponentsGitKey)
		}
		if namespace := stringValue(metadata["namespace"]); namespace != "" && namespace != "platform-components" {
			return fmt.Errorf("record at %s is in namespace %q, want platform-components", podplaneComponentsGitKey, namespace)
		}
		spec := ensureMap(obj, "spec")
		spec["url"] = source.URL
		if source.SecretRef != nil && source.SecretRef.Name != "" {
			spec["secretRef"] = map[string]any{"name": source.SecretRef.Name}
		} else {
			delete(spec, "secretRef")
		}
		ref := map[string]any{}
		if source.Ref.Branch != "" {
			ref["branch"] = source.Ref.Branch
		}
		if source.Ref.Tag != "" {
			ref["tag"] = source.Ref.Tag
		}
		if source.Ref.Semver != "" {
			ref["semver"] = source.Ref.Semver
		}
		if source.Ref.Commit != "" {
			ref["commit"] = source.Ref.Commit
		}
		if len(ref) > 0 {
			spec["ref"] = ref
		} else {
			delete(spec, "ref")
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(obj); err != nil {
			return fmt.Errorf("encode podplane-components GitRepository: %w", err)
		}
		records[i].Value = buf.Bytes()
		return nil
	}
	return fmt.Errorf("podplane seed file does not contain the podplane-components GitRepository at %s", podplaneComponentsGitKey)
}

// ensureMap returns the existing map value for key or creates and stores a new
// map when the key is absent or not already a map.
func ensureMap(parent map[string]any, key string) map[string]any {
	if child, ok := parent[key].(map[string]any); ok {
		return child
	}
	child := map[string]any{}
	parent[key] = child
	return child
}

// mapField returns a required object field with a contextual malformed-field error.
func mapField(parent map[string]any, key, context string) (map[string]any, error) {
	value, exists := parent[key]
	if !exists {
		value = map[string]any{}
		parent[key] = value
	}
	child, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s has malformed %s", context, key)
	}
	return child, nil
}

// deepMerge recursively merges src into dst, preserving existing nested maps
// and replacing non-map values.
func deepMerge(dst, src map[string]any) {
	for key, value := range src {
		if srcMap, ok := value.(map[string]any); ok {
			if dstMap, ok := dst[key].(map[string]any); ok {
				deepMerge(dstMap, srcMap)
				continue
			}
		}
		dst[key] = value
	}
}

// stringValue returns value when it is a string, otherwise returning the empty
// string.
func stringValue(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}
