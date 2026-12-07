// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clustercreate

import (
	"slices"

	"github.com/podplane/podplane/internal/clusterconfig"
)

// IP mode wizard choices.
const (
	dualStackChoice = "Dual-stack"
	ipv4OnlyChoice  = "IPv4-only"
	ipv6OnlyChoice  = "IPv6-only"
)

// ipModeForChoice returns the cluster.ip_mode value for an IP mode wizard
// choice.
func ipModeForChoice(choice string) string {
	switch choice {
	case ipv4OnlyChoice:
		return clusterconfig.IPModeIPv4Only
	case ipv6OnlyChoice:
		return clusterconfig.IPModeIPv6Only
	default:
		return clusterconfig.IPModeDualStack
	}
}

// configureNetworking applies wizard choices to both infrastructure and
// Kubernetes. ipMode is a cluster.ip_mode value.
func configureNetworking(cfg *clusterconfig.ClusterConfig, ipMode, nat string) {
	provider := &cfg.Cluster.Providers[0]
	cfg.Cluster.IPMode = ipMode
	// Replace the draft's networks with the defaults for the chosen IP mode.
	cfg.Cluster.Kubernetes.ClusterCIDR = clusterconfig.DefaultPodCIDRs(ipMode)
	cfg.Cluster.Kubernetes.ServiceCIDR = clusterconfig.DefaultServiceCIDRs(ipMode)
	cfg.Cluster.NAT = &clusterconfig.NAT{Mode: "provider"}
	if nat == "Nstance NAT" {
		arch, instance := "arm64", "t4g.small"
		ladder := []string{"t4g.small", "t4g.medium", "t4g.large"}
		if provider.Kind == "google" {
			arch, instance = "amd64", "e2-small"
			ladder = []string{"e2-small", "e2-medium", "e2-standard-2"}
		}
		cfg.Cluster.NAT = &clusterconfig.NAT{
			Mode:    "nstance",
			Groups:  map[string]clusterconfig.NATGroup{"nat": {Arch: arch, InstanceType: instance, SubnetPool: "public"}},
			Tenants: map[string]clusterconfig.TenantNAT{"default": {Group: "nat", InstanceTypeLadder: ladder}},
		}
	}
	if cfg.Cluster.NAT.Mode != "nstance" {
		return
	}
	for _, subnets := range provider.Zones {
		for i := range subnets {
			if slices.Contains(subnets[i].Services, "nstance") {
				subnets[i].Public = true
			}
		}
	}
}
