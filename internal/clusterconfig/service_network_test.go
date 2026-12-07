// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clusterconfig

import (
	"slices"
	"strings"
	"testing"
)

// TestClusterNetworkDefaults checks IP mode defaults and explicit CIDR overrides.
func TestClusterNetworkDefaults(t *testing.T) {
	for _, mode := range []string{"", "ipv4-only", "dual-stack", "ipv6-only"} {
		t.Run(mode, func(t *testing.T) {
			cluster := Cluster{IPMode: mode}
			pods := []string{"100.64.0.0/10", "fd64::/48"}
			services := []string{"198.18.0.0/15", "fdc6::/108"}
			switch mode {
			case "ipv4-only":
				pods, services = pods[:1], services[:1]
			case "ipv6-only":
				pods, services = pods[1:], services[1:]
			}
			if !slices.Equal(cluster.PodCIDRs(), pods) || !slices.Equal(cluster.ServiceCIDRs(), services) {
				t.Fatalf("unexpected defaults: pods=%v services=%v", cluster.PodCIDRs(), cluster.ServiceCIDRs())
			}
			cluster.Kubernetes.ClusterCIDR = []string{"fd01::/48"}
			cluster.Kubernetes.ServiceCIDR = []string{"fd02::/108"}
			if !slices.Equal(cluster.PodCIDRs(), []string{"fd01::/48"}) || !slices.Equal(cluster.ServiceCIDRs(), []string{"fd02::/108"}) {
				t.Fatal("explicit CIDRs were overridden")
			}
		})
	}
	if err := Validate(&ClusterConfig{Cluster: Cluster{IPMode: "ipv4"}}); err == nil || !strings.Contains(err.Error(), "cluster.ip_mode") {
		t.Fatalf("expected IP mode validation error, got %v", err)
	}
}

// TestServiceNetworkFromCIDRs verifies service CIDR validation and reserved addresses.
func TestServiceNetworkFromCIDRs(t *testing.T) {
	tests := []struct {
		name    string
		cidrs   []string
		api     []string
		dns     []string
		wantErr bool
	}{
		{name: "defaults", api: []string{"198.18.0.1", "fdc6::1"}, dns: []string{"198.19.255.254", "fdc6::ffff"}},
		{name: "IPv4 only", cidrs: []string{"10.96.0.0/12"}, api: []string{"10.96.0.1"}, dns: []string{"10.111.255.254"}},
		{name: "dual stack", cidrs: []string{"10.96.0.0/12", "fd00:1234::/108"}, api: []string{"10.96.0.1", "fd00:1234::1"}, dns: []string{"10.111.255.254", "fd00:1234::ffff"}},
		{name: "IPv6 only", cidrs: []string{"fd00::/108"}, api: []string{"fd00::1"}, dns: []string{"fd00::ffff"}},
		{name: "IPv6 primary", cidrs: []string{"fd00::/108", "10.96.0.0/12"}, api: []string{"fd00::1", "10.96.0.1"}, dns: []string{"fd00::ffff", "10.111.255.254"}},
		{name: "duplicate family", cidrs: []string{"10.96.0.0/12", "10.112.0.0/12"}, wantErr: true},
		{name: "noncanonical", cidrs: []string{"10.96.0.1/12"}, wantErr: true},
		{name: "too small", cidrs: []string{"10.0.0.0/31"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			network, err := ServiceNetworkFromCIDRs(tt.cidrs)
			if tt.wantErr {
				if err == nil {
					t.Fatal("ServiceNetworkFromCIDRs succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("ServiceNetworkFromCIDRs error = %v", err)
			}
			if len(network.API) != len(tt.api) {
				t.Fatalf("len(API) = %d, want %d", len(network.API), len(tt.api))
			}
			for i, want := range tt.api {
				if got := network.API[i].String(); got != want {
					t.Fatalf("API[%d] = %q, want %q", i, got, want)
				}
			}
			if len(network.CoreDNS) != len(tt.dns) {
				t.Fatalf("len(CoreDNS) = %d, want %d", len(network.CoreDNS), len(tt.dns))
			}
			for i, want := range tt.dns {
				if got := network.CoreDNS[i].String(); got != want {
					t.Fatalf("CoreDNS[%d] = %q, want %q", i, got, want)
				}
			}
		})
	}
}
