// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package netsyseed

import (
	"cmp"
	"encoding/json"
	"fmt"

	"github.com/netsy-dev/netsy/pkg/datafile"
)

// zotConfigKey is the ConfigMap holding the config file Zot reads at startup.
const zotConfigKey = "/registry/configmaps/platform-zot-registry/zot-registry-config"

// interpolateZotConfig sets the bearer token auth and storage driver in Zot's
// config file, which name the registry hostname, OIDC issuer, and object
// storage, to what the zot-registry chart renders from componentValues, the
// platform-components values. Flux renders the same ConfigMap later, but Zot
// mounts it with a subPath, which never sees updates, and its pods carry no
// config checksum to restart them. Seeds omit the captured cluster's bearer
// auth and storage driver, so without this Zot would start with neither.
func interpolateZotConfig(records []*datafile.Record, componentValues map[string]any) error {
	registry := zotRegistryValues(componentValues)
	storageDriver := zotStorageDriver(lookupMap(registry, "storage"))
	if stringValue(lookupMap(registry, "oidc")["issuer"]) == "" || storageDriver == nil {
		// The zot-registry chart fails to render these values, so Flux would
		// not render a working config either.
		return nil
	}
	for _, record := range records {
		if string(record.Key) != zotConfigKey {
			continue
		}
		return rewriteRecord(record, func(configMap map[string]any) error {
			return setZotConfig(configMap, zotBearerAuth(registry), storageDriver)
		})
	}
	return nil
}

// zotRegistryValues returns the zot-registry chart's platform.zotRegistry
// values from componentValues, or nil when there are none.
func zotRegistryValues(componentValues map[string]any) map[string]any {
	return lookupMap(componentChartValues(componentValues, "zot-registry"), "platform", "zotRegistry")
}

// setZotConfig replaces the bearer token auth and storage driver in a Zot
// config ConfigMap, keeping the config's other settings.
func setZotConfig(configMap, bearer, storageDriver map[string]any) error {
	data := ensureMap(configMap, "data")
	var config map[string]any
	if err := json.Unmarshal([]byte(stringValue(data["config.json"])), &config); err != nil {
		return fmt.Errorf("decode zot config: %w", err)
	}
	ensureMap(ensureMap(config, "http"), "auth")["bearer"] = bearer
	ensureMap(config, "storage")["storageDriver"] = storageDriver
	contents, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode zot config: %w", err)
	}
	data["config.json"] = string(contents)
	return nil
}

// zotBearerAuth returns the bearer token auth the zot-registry chart renders
// for its platform.zotRegistry values.
func zotBearerAuth(registry map[string]any) map[string]any {
	hostname := cmp.Or(stringValue(registry["registryHostname"]), "zot-registry")
	return map[string]any{
		"realm":   "https://" + hostname + "/zot/auth/token",
		"service": hostname,
		"oidc":    []any{zotOIDCIssuer(lookupMap(registry, "oidc"))},
	}
}

// zotStorageDriver returns the storage driver the zot-registry chart renders
// for its platform.zotRegistry.storage values, or nil when the chart fails to
// render them.
func zotStorageDriver(storage map[string]any) map[string]any {
	driver := cmp.Or(stringValue(storage["driver"]), "s3")
	out := map[string]any{"name": driver, "bucket": cmp.Or(stringValue(storage["bucket"]), "registry")}
	switch driver {
	case "s3":
		region := cmp.Or(stringValue(storage["region"]), "local")
		if region == "local" && stringValue(storage["endpoint"]) == "" {
			return nil
		}
		secure, ok := storage["secure"].(bool)
		out["region"] = region
		out["forcepathstyle"] = storage["forcePathStyle"] == true
		out["secure"] = secure || !ok
		out["skipverify"] = storage["skipVerify"] == true
		setIfNotEmpty(out, "regionendpoint", stringValue(storage["endpoint"]))
		setIfNotEmpty(out, "rootdirectory", stringValue(storage["rootDirectory"]))
		setIfNotEmpty(out, "accesskey", stringValue(storage["accessKeyID"]))
		setIfNotEmpty(out, "secretkey", stringValue(storage["secretAccessKey"]))
	case "gcs":
		// The chart's "//" keeps repositories at the bucket root; see its
		// helpers.
		out["rootdirectory"] = cmp.Or(stringValue(storage["rootDirectory"]), "//")
		setIfNotEmpty(out, "keyfile", stringValue(storage["keyfile"]))
	default:
		return nil
	}
	return out
}

// zotOIDCIssuer returns the bearer OIDC issuer entry the zot-registry chart
// renders for its platform.zotRegistry.oidc values.
func zotOIDCIssuer(oidc map[string]any) map[string]any {
	issuer := map[string]any{
		"issuer":    oidc["issuer"],
		"audiences": []any{oidc["audience"]},
		"claimMapping": map[string]any{
			"username": "claims." + cmp.Or(stringValue(oidc["usernameClaim"]), "email"),
			"groups":   "claims." + cmp.Or(stringValue(oidc["groupsClaim"]), "groups"),
		},
	}
	for _, key := range []string{"certificateAuthority", "certificateAuthorityFile"} {
		setIfNotEmpty(issuer, key, stringValue(oidc[key]))
	}
	return issuer
}
