// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clusterconfig

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"net/netip"
)

// Cluster IP modes accepted by cluster.ip_mode.
const (
	IPModeIPv4Only  = "ipv4-only"
	IPModeDualStack = "dual-stack"
	IPModeIPv6Only  = "ipv6-only"
)

// Default Kubernetes networks for each address family.
const (
	defaultPodCIDRv4     = "100.64.0.0/10"
	defaultPodCIDRv6     = "fd64::/48"
	defaultServiceCIDRv4 = "198.18.0.0/15"
	defaultServiceCIDRv6 = "fdc6::/108"
)

const ipv6DNSOffset = 65535

// ResolvedIPMode returns the cluster's IP mode, defaulting to dual-stack.
func (c Cluster) ResolvedIPMode() string {
	if c.IPMode == "" {
		return IPModeDualStack
	}
	return c.IPMode
}

// PodCIDRs returns explicit Pod networks or defaults for the cluster's IP mode.
func (c Cluster) PodCIDRs() []string {
	if len(c.Kubernetes.ClusterCIDR) > 0 {
		return c.Kubernetes.ClusterCIDR
	}
	return DefaultPodCIDRs(c.IPMode)
}

// ServiceCIDRs returns explicit Service networks or defaults for the cluster's IP mode.
func (c Cluster) ServiceCIDRs() []string {
	if len(c.Kubernetes.ServiceCIDR) > 0 {
		return c.Kubernetes.ServiceCIDR
	}
	return DefaultServiceCIDRs(c.IPMode)
}

// DefaultPodCIDRs returns the default Pod networks for an IP mode.
func DefaultPodCIDRs(ipMode string) []string {
	return networksForIPMode(ipMode, defaultPodCIDRv4, defaultPodCIDRv6)
}

// DefaultServiceCIDRs returns the default Service networks for an IP mode.
func DefaultServiceCIDRs(ipMode string) []string {
	return networksForIPMode(ipMode, defaultServiceCIDRv4, defaultServiceCIDRv6)
}

// networksForIPMode returns the networks among v4 and v6 that ipMode enables.
// An empty ipMode is dual-stack.
func networksForIPMode(ipMode, v4, v6 string) []string {
	switch ipMode {
	case IPModeIPv4Only:
		return []string{v4}
	case IPModeIPv6Only:
		return []string{v6}
	default:
		return []string{v4, v6}
	}
}

// ServiceNetwork contains canonical service networks and reserved addresses.
type ServiceNetwork struct {
	CIDRs   []string
	API     []netip.Addr
	CoreDNS []netip.Addr
}

// ServiceNetworkFromCIDRs validates Kubernetes service CIDRs and returns their reserved addresses.
func ServiceNetworkFromCIDRs(cidrs []string) (ServiceNetwork, error) {
	if len(cidrs) == 0 {
		cidrs = DefaultServiceCIDRs(IPModeDualStack)
	}
	if len(cidrs) > 2 {
		return ServiceNetwork{}, fmt.Errorf("service_cidr supports at most two networks")
	}
	var out ServiceNetwork
	seen4, seen6 := false, false
	for i, raw := range cidrs {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			return out, fmt.Errorf("service_cidr[%d] %q is invalid: %w", i, raw, err)
		}
		if p != p.Masked() {
			return out, fmt.Errorf("service_cidr[%d] %q is not canonical (use %q)", i, raw, p.Masked())
		}
		is4 := p.Addr().Is4()
		if (is4 && seen4) || (!is4 && seen6) {
			return out, fmt.Errorf("service_cidr contains duplicate %s networks", map[bool]string{true: "IPv4", false: "IPv6"}[is4])
		}
		seen4, seen6 = seen4 || is4, seen6 || !is4
		dns := coreDNSAddr(p)
		if !p.Contains(dns) || dns.Compare(p.Addr().Next()) <= 0 {
			return out, fmt.Errorf("service_cidr %q has insufficient capacity for the Kubernetes API and DNS services", raw)
		}
		out.CIDRs = append(out.CIDRs, p.String())
		out.API = append(out.API, p.Addr().Next())
		out.CoreDNS = append(out.CoreDNS, dns)
	}
	return out, nil
}

// coreDNSAddr returns the address reserved for CoreDNS within p.
func coreDNSAddr(p netip.Prefix) netip.Addr {
	offset := uint64(ipv6DNSOffset)
	if p.Addr().Is4() {
		hostBits := 32 - p.Bits()
		if hostBits < 2 {
			return netip.Addr{}
		}
		offset = uint64(1)<<hostBits - 2
	}
	b := p.Addr().As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	lo, carry := bits.Add64(lo, offset, 0)
	hi, _ = bits.Add64(hi, 0, carry)
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	addr := netip.AddrFrom16(b)
	if p.Addr().Is4() {
		addr = addr.Unmap()
	}
	return addr
}
