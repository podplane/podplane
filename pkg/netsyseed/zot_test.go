// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"encoding/json"
	"testing"

	"github.com/netsy-dev/netsy/pkg/datafile"
)

// TestInterpolateZotConfigReplacesCapturedAuthAndStorage checks Zot, which
// reads its config once at startup, issues tokens for this cluster's registry
// hostname, trusts its OIDC issuer, and stores images in its bucket rather
// than the capture's, and keeps its other settings.
func TestInterpolateZotConfigReplacesCapturedAuthAndStorage(t *testing.T) {
	captured := `{"kind":"ConfigMap","data":{"config.json":"{\"http\":{\"auth\":{\"bearer\":{\"oidc\":[{\"issuer\":\"https://oidc.localhost:52440/oidc\",\"audiences\":[\"default\"],\"certificateAuthority\":\"captured-ca\"}],\"realm\":\"https://default-registry.local/zot/auth/token\",\"service\":\"default-registry.local\"}},\"port\":\"5000\"},\"storage\":{\"dedupe\":false,\"rootDirectory\":\"/var/lib/registry\",\"storageDriver\":{\"name\":\"s3\",\"regionendpoint\":\"http://10.0.2.2:52439/s3/cache\",\"accesskey\":\"test\",\"secure\":false}}}"}}`
	records := []*datafile.Record{{Key: []byte(zotConfigKey), Value: []byte(captured)}}
	values := map[string]any{"platform": map[string]any{"components": map[string]any{"values": map[string]any{
		"zot-registry": map[string]any{"platform": map[string]any{"zotRegistry": map[string]any{
			"registryHostname": "dev-registry.local",
			"oidc":             map[string]any{"issuer": "https://oidc.example.com", "audience": "dev-client", "usernameClaim": "sub"},
			"storage":          map[string]any{"driver": "s3", "bucket": "dev-registry", "region": "us-east-1"},
		}}},
	}}}}

	if err := interpolateZotConfig(records, values); err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(decodeTestObject(t, records[0])["data"].(map[string]any)["config.json"].(string)), &config); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "zot config", config, map[string]any{
		"http": map[string]any{
			"auth": map[string]any{"bearer": map[string]any{
				"oidc": []any{map[string]any{
					"issuer":       "https://oidc.example.com",
					"audiences":    []any{"dev-client"},
					"claimMapping": map[string]any{"username": "claims.sub", "groups": "claims.groups"},
				}},
				"realm":   "https://dev-registry.local/zot/auth/token",
				"service": "dev-registry.local",
			}},
			"port": "5000",
		},
		"storage": map[string]any{
			"dedupe":        false,
			"rootDirectory": "/var/lib/registry",
			"storageDriver": map[string]any{"name": "s3", "bucket": "dev-registry", "region": "us-east-1", "forcepathstyle": false, "secure": true, "skipverify": false},
		},
	})
}

// TestInterpolateZotConfigWithoutIssuer checks a cluster with no Zot issuer
// leaves the seeded config alone.
func TestInterpolateZotConfigWithoutIssuer(t *testing.T) {
	const seeded = `{"kind":"ConfigMap","data":{"config.json":"{}"}}`
	records := []*datafile.Record{{Key: []byte(zotConfigKey), Value: []byte(seeded)}}

	if err := interpolateZotConfig(records, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if got := string(records[0].Value); got != seeded {
		t.Fatalf("zot config = %s, want %s", got, seeded)
	}
}

// TestZotStorageDriver checks the storage driver matches what the zot-registry
// chart renders, including its defaults, and that values the chart rejects
// render nothing.
func TestZotStorageDriver(t *testing.T) {
	tests := []struct {
		name    string
		storage map[string]any
		want    map[string]any
	}{
		{
			name:    "local fake S3",
			storage: map[string]any{"endpoint": "https://10.0.2.2:52439/s3/cache", "forcePathStyle": true, "skipVerify": true, "accessKeyID": "test", "secretAccessKey": "test"},
			want:    map[string]any{"name": "s3", "bucket": "registry", "region": "local", "forcepathstyle": true, "secure": true, "skipverify": true, "regionendpoint": "https://10.0.2.2:52439/s3/cache", "accesskey": "test", "secretkey": "test"},
		},
		{
			name:    "insecure S3",
			storage: map[string]any{"region": "us-east-1", "secure": false, "rootDirectory": "zot"},
			want:    map[string]any{"name": "s3", "bucket": "registry", "region": "us-east-1", "forcepathstyle": false, "secure": false, "skipverify": false, "rootdirectory": "zot"},
		},
		{
			name:    "GCS bucket root",
			storage: map[string]any{"driver": "gcs", "bucket": "dev-registry", "region": "ignored"},
			want:    map[string]any{"name": "gcs", "bucket": "dev-registry", "rootdirectory": "//"},
		},
		{name: "local region without endpoint", storage: map[string]any{}},
		{name: "unknown driver", storage: map[string]any{"driver": "azure", "region": "eastus"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := zotStorageDriver(tt.storage)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("zotStorageDriver = %v, want nil", got)
				}
				return
			}
			assertJSON(t, "storage driver", got, tt.want)
		})
	}
}
