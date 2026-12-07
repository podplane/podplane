// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"testing"

	"github.com/netsy-dev/netsy/pkg/datafile"
)

// TestInterpolateCoreDNSStaticRecords checks CoreDNS serves this cluster's
// static records, in the coredns chart's format, and none when it has none.
func TestInterpolateCoreDNSStaticRecords(t *testing.T) {
	tests := []struct {
		name          string
		staticRecords map[string]any
		want          string
	}{
		{
			name:          "records",
			staticRecords: map[string]any{"host.podplane.internal": []any{"10.0.2.99", "fd00::2"}, "a.example": []any{"10.0.0.1"}},
			want:          "10.0.0.1 a.example\n10.0.2.99 host.podplane.internal\nfd00::2 host.podplane.internal\n",
		},
		{name: "no records"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			records := []*datafile.Record{{Key: []byte(coreDNSStaticRecordsKey), Value: []byte(`{"kind":"ConfigMap","data":{"hosts":"10.0.2.2 host.podplane.internal\n"}}`)}}
			values := map[string]any{"platform": map[string]any{"components": map[string]any{"values": map[string]any{
				"coredns": map[string]any{"platform": map[string]any{"coredns": map[string]any{"staticRecords": tt.staticRecords}}},
			}}}}
			if err := interpolateCoreDNSStaticRecords(records, values); err != nil {
				t.Fatal(err)
			}
			if got := decodeTestObject(t, records[0])["data"].(map[string]any)["hosts"]; got != tt.want {
				t.Fatalf("hosts = %q, want %q", got, tt.want)
			}
		})
	}
}
