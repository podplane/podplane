// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"maps"
	"slices"
	"strings"

	"github.com/netsy-dev/netsy/pkg/datafile"
)

// coreDNSStaticRecordsKey is the ConfigMap holding CoreDNS's static hosts file.
const coreDNSStaticRecordsKey = "/registry/configmaps/platform-coredns/platform-coredns-static-records"

// interpolateCoreDNSStaticRecords sets CoreDNS's static hosts file to the one
// the coredns chart renders from componentValues, the platform-components
// values. Seeds reset the captured cluster's records, which name its host
// address, and CoreDNS serves the file as soon as it starts.
func interpolateCoreDNSStaticRecords(records []*datafile.Record, componentValues map[string]any) error {
	staticRecords := lookupMap(componentChartValues(componentValues, "coredns"), "platform", "coredns", "staticRecords")
	for _, record := range records {
		if string(record.Key) != coreDNSStaticRecordsKey {
			continue
		}
		return rewriteRecord(record, func(configMap map[string]any) error {
			ensureMap(configMap, "data")["hosts"] = coreDNSHostsFile(staticRecords)
			return nil
		})
	}
	return nil
}

// coreDNSHostsFile returns a hosts file with one line per address of each
// hostname in staticRecords, ordered by hostname as the chart renders it.
func coreDNSHostsFile(staticRecords map[string]any) string {
	var hosts strings.Builder
	for _, hostname := range slices.Sorted(maps.Keys(staticRecords)) {
		addresses, _ := staticRecords[hostname].([]any)
		for _, address := range addresses {
			hosts.WriteString(stringValue(address) + " " + hostname + "\n")
		}
	}
	return hosts.String()
}
