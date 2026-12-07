// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package tfgen

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/podplane/podplane/internal/clusterconfig"
	"github.com/podplane/podplane/internal/deps"
	"github.com/podplane/podplane/internal/oidcconfig"
)

// sampleVMConfigManifest returns a small vmconfig manifest for tfgen tests.
func sampleVMConfigManifest(kind string, arch string) *deps.Manifest {
	return &deps.Manifest{VMConfig: deps.VMConfig{
		Version: "2026.01.01",
		Kind:    kind,
		OS: deps.OSInfo{
			Name: deps.OS,
			Arch: arch,
		},
		Dependencies: map[string]deps.Dependency{
			"runc": {
				Version: "1.2.3",
				URL:     "https://example.com/deps/runc",
				Digest:  "sha256:" + strings.Repeat("a", 64),
			},
			"vmconfig": {
				Version: "2026.01.01",
				URL:     "https://example.com/deps/vmconfig.tar.gz",
				Type:    "tar.gz",
				Digest:  "sha256:" + strings.Repeat("b", 64),
			},
		},
	}}
}

// testClusterOptions returns fixed dependency inputs so cluster tfgen tests do
// not read the local deps cache or fetch remote manifests.
func testClusterOptions(cfg *clusterconfig.ClusterConfig) ClusterOptions {
	opts := ClusterOptions{
		DepsMirrorURL:    "https://deps.podplane.dev",
		NstanceModuleDir: "../../cache/deps/tf/modules/nstance/2.0.1",
		SeedPath:         "/cache/seeds/snapshot.netsy",
	}
	for _, target := range RequiredVMTargets(cfg) {
		manifest := sampleVMConfigManifest(target.Kind, target.Arch)
		if cfg.Cluster.Tunnel != nil && (target.Kind == "knc" || target.Kind == "nst") {
			manifest.VMConfig.Images = []deps.VMConfigImage{{
				Image: "cloudflare/cloudflared:2026.1.0", Digest: "sha256:" + strings.Repeat("c", 64),
				Size: 1024, Platform: "linux/" + target.Arch,
			}}
		}
		raw, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			panic(err)
		}
		opts.VMConfigManifests = append(opts.VMConfigManifests, VMConfigManifest{
			Kind: target.Kind, Arch: target.Arch,
			Filename: "vmconfig_" + target.Kind + "_debian-13_" + target.Arch + ".json", JSON: append(raw, '\n'),
		})
	}
	return opts
}

// sampleClusterConfig returns an AWS cluster with NLBs and provider-managed NAT.
func sampleClusterConfig() *clusterconfig.ClusterConfig {
	return &clusterconfig.ClusterConfig{Cluster: clusterconfig.Cluster{
		ID:     "test-cluster",
		Name:   "Test Cluster",
		OIDC:   clusterconfig.OIDC{IssuerURL: "https://auth.example.com", SigningAlgs: []string{"RS256", "ES256"}},
		SPIFFE: clusterconfig.SPIFFE{TrustDomain: "k8s.example.com"},
		Secrets: clusterconfig.Secrets{DefaultProvider: "aws-secrets-manager", Providers: map[string]clusterconfig.SecretsProvider{
			"aws-secrets-manager": {Kind: "aws", ObjectType: "secretsmanager"},
		}},
		Domains: []clusterconfig.Domain{{
			Zone:     "example.com",
			Provider: &clusterconfig.DomainProvider{Kind: "aws-route53"},
		}},
		Registry: clusterconfig.Registry{Hostname: "registry.example.com"},
		Kubernetes: clusterconfig.Kubernetes{
			APIHostname:     "k8s.example.com",
			APIPort:         6443,
			APILoadBalancer: "api",
		},
		Seed: clusterconfig.Seed{Name: "platform", Version: "v1.0.0-1", Digest: "sha512:" + strings.Repeat("0", 128)},
		NAT:  &clusterconfig.NAT{Mode: "provider"},
		Pools: map[string]clusterconfig.Pool{
			"control-plane": {Arch: "arm64", InstanceType: "t4g.medium", Size: 1},
			"ingress":       {Arch: "arm64", InstanceType: "t4g.medium", Size: 2},
		},
		Providers: []clusterconfig.Provider{{
			Kind:    "aws",
			Region:  "us-east-1",
			Account: "123456789012",
			VPC:     clusterconfig.VPC{V4CIDR: "172.18.0.0/16"},
			Zones: map[string][]clusterconfig.Subnet{
				"us-east-1a": {
					{V4CIDR: "172.18.10.0/28", Services: []string{"nat", "nlb"}, Public: true},
					{V4CIDR: "172.18.20.0/28", Services: []string{"nstance"}},
					{V4CIDR: "172.18.1.0/24", Pool: "control-plane"},
					{V4CIDR: "172.18.2.0/24", Pool: "ingress"},
				},
			},
			LoadBalancers: map[string]clusterconfig.LoadBalancer{
				"main": {
					Public:  true,
					Subnets: "public",
					Listeners: []clusterconfig.Listener{
						{Port: 443, Pool: "ingress"},
					},
				},
				"api": {
					Public:  true,
					Subnets: "public",
					Listeners: []clusterconfig.Listener{
						{Port: 6443, Pool: "control-plane"},
					},
				},
			},
		}},
	}}
}

// TestGenerateClusterScenarios compares complete Terraform output for two representative deployments.
func TestGenerateClusterScenarios(t *testing.T) {
	for _, scenario := range []string{"aws-nlb-provider-nat", "google-tunnel-nstance-nat"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := sampleClusterConfig()
			if scenario == "google-tunnel-nstance-nat" {
				provider := &cfg.Cluster.Providers[0]
				provider.Kind, provider.Region, provider.Project = "google", "us-central1", "test-project"
				provider.Account = ""
				provider.LoadBalancers = nil
				subnets := provider.Zones["us-east-1a"]
				subnets[0].Services = []string{"nat"}
				subnets[1].Public = true
				provider.Zones = map[string][]clusterconfig.Subnet{"us-central1-a": subnets}
				for name, pool := range cfg.Cluster.Pools {
					pool.Arch, pool.InstanceType = "amd64", "e2-medium"
					cfg.Cluster.Pools[name] = pool
				}
				cfg.Cluster.Secrets = clusterconfig.Secrets{
					DefaultProvider: "google-secret-manager",
					Providers: map[string]clusterconfig.SecretsProvider{
						"google-secret-manager": {Kind: "gcp", ProjectID: "test-project"},
					},
				}
				cfg.Cluster.Domains = []clusterconfig.Domain{{Zone: "example.com"}}
				cfg.Cluster.Kubernetes.APIPort = 443
				cfg.Cluster.Kubernetes.APILoadBalancer = ""
				cfg.Cluster.Tunnel = &clusterconfig.Tunnel{
					Kind: "cloudflare", ID: "cbe15ed8-50dc-4e69-a1d0-9e1909ec4ce8", CredentialSecret: "tunnel-credentials",
				}
				cfg.Cluster.NAT = &clusterconfig.NAT{
					Mode: "nstance", FixedPublicIPv4Count: 2,
					Groups: map[string]clusterconfig.NATGroup{
						"nat": {Arch: "amd64", InstanceType: "e2-small", SubnetPool: "public"},
					},
					Tenants: map[string]clusterconfig.TenantNAT{
						"default": {Group: "nat", InstanceTypeLadder: []string{"e2-small", "e2-medium", "e2-standard-2"}},
					},
				}
			}
			files, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
			if err != nil {
				t.Fatal(err)
			}
			terraformFiles := 0
			for _, file := range files {
				if file.Type == FileTypeTerraform {
					terraformFiles++
					name := strings.TrimSuffix(file.Name, ".tf") + ".expected.tf"
					assertExpectedTerraform(t, filepath.Join(scenario, name), file.Content)
				}
			}
			if terraformFiles != 8 {
				t.Fatalf("generated %d Terraform files, want 8", terraformFiles)
			}
			for _, profile := range []string{"agentic", "minimal", "none", ""} {
				cfg.Cluster.Seed.Name = profile
				profileFiles, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
				if err != nil {
					t.Fatalf("profile %q: %v", profile, err)
				}
				contents := fileContents(profileFiles)
				seeded := profile != "none" && profile != ""
				main := contents["podplane.cluster.main.tf"]
				if strings.Count(main, `resource "podplane_nstance_registration_key" "cluster"`) != 1 || !strings.Contains(main, "depends_on = [podplane_nstance_registration_key.cluster") {
					t.Errorf("profile %q: registration key must be provisioned once before server startup", profile)
				}
				if strings.Contains(main, `"podplane_nstance_ca"`) != seeded || strings.Contains(main, "seed_path") != seeded {
					t.Errorf("profile %q: seed upload and pre-provisioned CA must exist only for seeded clusters", profile)
				}
				if strings.Contains(main, "NETSY_SEED_REQUIRED") || strings.Contains(main, "netsy-seed-ready") {
					t.Errorf("profile %q: unexpected VM startup protocol", profile)
				}
				for name, content := range fileContents(profileFiles) {
					if profile == "agentic" {
						if content != fileContents(files)[name] {
							t.Errorf("agentic and platform Terraform differ in %s", name)
						}
					} else if strings.Contains(content, "nstance_bootstrap =") || strings.Contains(content, `NSTANCE_SLEEP_ENABLED = "true"`) || strings.Contains(content, `NSTANCE_TUNNEL_ENABLED = "true"`) {
						t.Errorf("profile %q unexpectedly enables platform lifecycle in %s", profile, name)
					}
				}
			}
		})
	}
}

// TestClusterIPMode checks that workload networking and Kubernetes defaults agree.
func TestClusterIPMode(t *testing.T) {
	for _, mode := range []string{"ipv4-only", "dual-stack", "ipv6-only"} {
		t.Run(mode, func(t *testing.T) {
			cfg := sampleClusterConfig()
			cfg.Cluster.IPMode = mode
			cfg.Cluster.Kubernetes.ClusterCIDR = nil
			cfg.Cluster.Kubernetes.ServiceCIDR = nil
			files, err := GenerateCluster(filepath.Join(t.TempDir(), "cluster.jsonc"), cfg, testClusterOptions(cfg))
			if err != nil {
				t.Fatal(err)
			}
			pods := []cty.Value{cty.StringVal("100.64.0.0/10"), cty.StringVal("fd64::/48")}
			services := []cty.Value{cty.StringVal("198.18.0.0/15"), cty.StringVal("fdc6::/108")}
			switch mode {
			case "ipv4-only":
				pods, services = pods[:1], services[:1]
			case "ipv6-only":
				pods, services = pods[1:], services[1:]
			}
			want := map[string]cty.Value{
				"ip_mode":                 cty.StringVal(mode),
				"vpc_cidr_ipv4":           cty.StringVal(cfg.Cluster.Providers[0].VPC.V4CIDR),
				"kubernetes_cluster_cidr": cty.TupleVal(pods),
				"kubernetes_service_cidr": cty.TupleVal(services),
			}
			for _, file := range files {
				if file.Type != FileTypeTerraform {
					continue
				}
				parsed, diags := hclsyntax.ParseConfig([]byte(file.Content), file.Name, hcl.InitialPos)
				if diags.HasErrors() {
					t.Fatal(diags)
				}
				for _, block := range parsed.Body.(*hclsyntax.Body).Blocks {
					if block.Type != "variable" {
						continue
					}
					if expected, ok := want[block.Labels[0]]; ok {
						got, diags := block.Body.Attributes["default"].Expr.Value(nil)
						if diags.HasErrors() || !got.RawEquals(expected) {
							t.Fatalf("%s = %v (%v), want %v", block.Labels[0], got, diags, expected)
						}
						delete(want, block.Labels[0])
					}
				}
			}
			if len(want) != 0 {
				t.Fatalf("missing inputs: %v", want)
			}
		})
	}
}

// TestGoogleRegistryReaderPermissions checks node registry reads without reducing Netsy access.
func TestGoogleRegistryReaderPermissions(t *testing.T) {
	cfg, err := clusterconfig.NewDraftConfig("google")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Cluster.Providers[0].Project = "example-project"
	secrets := cfg.Cluster.Secrets.Providers[cfg.Cluster.Secrets.DefaultProvider]
	secrets.ProjectID = "example-project"
	cfg.Cluster.Secrets.Providers[cfg.Cluster.Secrets.DefaultProvider] = secrets
	files, err := GenerateCluster(filepath.Join(t.TempDir(), "cluster.jsonc"), cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatal(err)
	}
	parsed, diags := hclsyntax.ParseConfig([]byte(fileContents(files)["podplane.cluster.roles.tf"]), "roles.tf", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	for _, b := range parsed.Body.(*hclsyntax.Body).Blocks {
		if b.Type != "resource" || b.Labels[0] != "google_storage_bucket_iam_member" || b.Labels[1] != "podplane_agent" {
			continue
		}
		for bucket, want := range map[string]string{"registry": "roles/storage.objectViewer", "netsy": "roles/storage.objectAdmin"} {
			ctx := &hcl.EvalContext{Variables: map[string]cty.Value{"each": cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal(bucket)})}}
			role, diags := b.Body.Attributes["role"].Expr.Value(ctx)
			if diags.HasErrors() || !role.RawEquals(cty.StringVal(want)) {
				t.Fatalf("node access to %s = %v (%v), want %s", bucket, role, diags, want)
			}
		}
		return
	}
	t.Fatal("node bucket permissions missing")
}

// TestGenerateNLBIngressCertificates checks NLB clusters do not provision node
// ingress certificates, whether or not ACME is enabled.
func TestGenerateNLBIngressCertificates(t *testing.T) {
	for _, acme := range []bool{false, true} {
		cfg := sampleClusterConfig()
		if acme {
			cfg.Cluster.ACME = &clusterconfig.ACME{Email: "admin@example.com"}
		}
		files, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
		if err != nil {
			t.Fatal(err)
		}
		var contents strings.Builder
		for _, file := range files {
			if file.Type == FileTypeTerraform {
				contents.WriteString(file.Content)
			}
		}
		for _, want := range []string{`"ingress.server"`, `"ingress.server.crt"`} {
			if strings.Contains(contents.String(), want) {
				t.Errorf("ACME=%v: NLB cluster unexpectedly provisions %s", acme, want)
			}
		}
	}
}

// TestGenerateAWSClusterTerraform verifies the generated AWS cluster Terraform
// contains the expected provider modules and group references.
func TestGenerateAWSClusterTerraform(t *testing.T) {
	cfg := sampleClusterConfig()
	files, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster returned error: %v", err)
	}
	if len(files) != 11 {
		t.Fatalf("len(files) = %d, want 11", len(files))
	}
	contents := fileContents(files)
	for _, name := range []string{
		"podplane.cluster.main.tf",
		"podplane.cluster.buckets.tf",
		"podplane.cluster.dns.tf",
		"podplane.cluster.roles.tf",
		"podplane.cluster.inputs.runtime.tf",
		"podplane.cluster.inputs.vm.tf",
		"podplane.cluster.inputs.infra.tf",
		"podplane.cluster.outputs.tf",
		".podplane/vmconfig_knc_debian-13_arm64.json",
		".podplane/vmconfig_knd_debian-13_arm64.json",
		".podplane/vmconfig_nst_debian-13_arm64.json",
	} {
		if _, ok := contents[name]; !ok {
			t.Fatalf("generated files missing %s: %#v", name, files)
		}
	}
	got := contents["podplane.cluster.main.tf"] + contents["podplane.cluster.buckets.tf"] + contents["podplane.cluster.dns.tf"] + contents["podplane.cluster.roles.tf"] + contents["podplane.cluster.inputs.runtime.tf"] + contents["podplane.cluster.inputs.vm.tf"] + contents["podplane.cluster.inputs.infra.tf"] + contents["podplane.cluster.outputs.tf"]
	for _, want := range []string{
		`provider "aws"`,
		`module "network_123456789012_us_east_1"`,
		`source = "podplane/podplane"`,
		`resource "podplane_netsy_seed_s3" "cluster"`,
		`resource "podplane_workload_ca_key" "cluster"`,
		`secrets_provider = "aws-secrets-manager"`,
		`key_prefix = "test-cluster"`,
		`depends_on = [podplane_nstance_ca.cluster, aws_iam_role_policy_attachment.ebs_csi, aws_iam_role_policy.podplane_knc, podplane_workload_ca_key.cluster, aws_iam_role_policy.podplane_workload_ca_key]`,
		`resource "aws_iam_role" "ebs_csi"`,
		`arn:${data.aws_partition.current.partition}:iam::aws:policy/service-role/AmazonEBSCSIDriverPolicy`,
		`controller = { podAnnotations = { "iam.amazonaws.com/role" = aws_iam_role.ebs_csi.arn } }`,
		`"csi-aws-ebs" = { namespaceAnnotations = { "iam.amazonaws.com/allowed-roles" = jsonencode([aws_iam_role.ebs_csi.arn]) } }`,
		`cluster_config_path = "${path.module}/podplane.cluster.jsonc"`,
		`bucket = aws_s3_bucket.podplane_cluster["netsy"].bucket`,
		`region = local.aws_region`,
		`certificates = local.certificates`,
		`templates = local.templates`,
		`data "podplane_userdata" "knc_arm64"`,
		`manifest_json = file("${path.module}/.podplane/vmconfig_knc_debian-13_arm64.json")`,
		`immutable_ssh_authorized_keys = var.immutable_ssh_authorized_keys`,
		`enable_ssm = var.enable_ssm`,
		`content = base64encode(data.podplane_userdata.knc_arm64.content)`,
		`vars = merge(local.mutable_env, { NSTANCE_EBPF_PORTS = "6443" })`,
		`vars = merge(local.mutable_env, { NSTANCE_EBPF_PORTS = "443" })`,
		`"main" = { listeners = [{ port = 443, target_port = 443, proxy_port = 443 }]`,
		`"api" = { listeners = [{ port = 6443, target_port = 6443, proxy_port = 6443 }]`,
		`subnets = "public", public = true`,
		`load_balancers = {`,
		`load_balancers = ["main"]`,
		`load_balancers = ["api"]`,
		`server_userdata = data.podplane_userdata.nst_arm64_us_east_1a.content`,
		`managed_dns_zones = {`,
		`managed_dns_records = {`,
		`resource "aws_route53_record" "managed_ipv4"`,
		`resource "aws_route53_record" "managed_ipv6"`,
		`zone_id = module.network_123456789012_us_east_1.load_balancers[each.value.load_balancer].zone_id`,
		`REGISTRY_ASSUME_ROLE = aws_iam_role.podplane_cluster["registry-read-only"].arn`,
		`output "registry_read_write_role_arn"`,
		`secretsmanager:GetSecretValue`,
		`secret:/test-cluster/workload-ca-key-*`,
		`sid = "ManagePodplaneIngressCertificates"`,
		`secretsmanager:CreateSecret`,
		`secretsmanager:PutSecretValue`,
		`secret:/test-cluster/platform-cluster/ingress-certificates/*`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("generated cluster tf missing %q:\n%s", want, got)
		}
	}
	if count := strings.Count(contents["podplane.cluster.inputs.runtime.tf"], "sensitive = true"); count != 6 {
		t.Fatalf("sensitive runtime variables = %d, want 6", count)
	}
	if strings.Contains(contents["podplane.cluster.outputs.tf"], `output "mutable_env"`) {
		t.Fatal("generated outputs expose internal mutable_env")
	}
	if strings.Contains(got, "local.instance_vars") {
		t.Fatalf("generated cluster tf must not put immutable inputs in Nstance runtime vars:\n%s", got)
	}
	if strings.Contains(got, "IMMUTABLE_SSH_AUTHORIZED_KEYS=") {
		t.Fatalf("generated Terraform must not embed rendered userdata:\n%s", got)
	}
	if strings.Contains(got, "pool_disk_sizes") {
		t.Fatalf("generated Terraform must not advertise disk sizing as an independent override:\n%s", got)
	}
	for _, forbidden := range []string{"PRIVATE KEY", "private_key", "secret_value", "value = podplane_workload_ca_key"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("generated Terraform contains forbidden workload CA material path %q", forbidden)
		}
	}

	// ACME adds a dedicated Route53 role and passes runtime-generated values
	// through the generic Netsy seed values overlay.
	cfg.Cluster.ACME = &clusterconfig.ACME{Email: "ops@example.com"}
	acmeFiles, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster with ACME returned error: %v", err)
	}
	acme := fileContents(acmeFiles)
	for _, want := range []string{
		`resource "aws_iam_role" "acme_route53"`,
		`"route53:ChangeResourceRecordSets"`,
		`variable = "route53:ChangeResourceRecordSetsRecordTypes"`,
		`values = ["TXT"]`,
		`resources = [for zone in data.aws_route53_zone.managed : zone.arn]`,
		`values_content = yamlencode({`,
		`"podplane-operator" = {`,
		`roleARN = aws_iam_role.acme_route53[0].arn`,
		`hostedZoneID = zone.zone_id`,
		`region = local.aws_region`,
	} {
		if !strings.Contains(acme["podplane.cluster.roles.tf"]+acme["podplane.cluster.main.tf"], want) {
			t.Fatalf("generated ACME Terraform missing %q", want)
		}
	}
	for _, obsolete := range []string{"route53_role_arn", "route53_hosted_zones", "\n  values = yamlencode("} {
		if strings.Contains(acme["podplane.cluster.main.tf"], obsolete) {
			t.Fatalf("generated seed resource contains provider-specific attribute %q", obsolete)
		}
	}
	if strings.Contains(acme["podplane.cluster.roles.tf"], "route53:ListResourceRecordSets") {
		t.Fatal("generated ACME policy permits unnecessary Route53 record listing")
	}
	cfg.Cluster.ACME = nil
	infra := contents["podplane.cluster.inputs.infra.tf"]
	for _, want := range []string{`default = ""`, `default = "172.18.0.0/16"`, `subnets = {`} {
		if !strings.Contains(infra, want) {
			t.Fatalf("generated infra inputs missing %q:\n%s", want, infra)
		}
	}
	if strings.Contains(contents["podplane.cluster.main.tf"], "TELEMETRY_ENABLED = tostring(var.telemetry_enabled)") || !strings.Contains(contents["podplane.cluster.main.tf"], "if value != null") {
		t.Fatalf("generated mutable env must omit unset vmconfig-owned defaults:\n%s", contents["podplane.cluster.main.tf"])
	}
	if !strings.Contains(contents[".podplane/vmconfig_knc_debian-13_arm64.json"], `"kind": "knc"`) {
		t.Fatalf("generated manifest copy is invalid:\n%s", contents[".podplane/vmconfig_knc_debian-13_arm64.json"])
	}

	// CIDRs are runtime inputs. A JSON CIDR change must affect only runtime inputs.
	cfg.Cluster.Kubernetes.ClusterCIDR = []string{"100.64.0.0/10"}
	changedFiles, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster after CIDR change returned error: %v", err)
	}
	changed := fileContents(changedFiles)
	if changed["podplane.cluster.inputs.runtime.tf"] == contents["podplane.cluster.inputs.runtime.tf"] {
		t.Fatal("Kubernetes CIDR change did not affect runtime impact inputs")
	}
	if changed["podplane.cluster.inputs.infra.tf"] != contents["podplane.cluster.inputs.infra.tf"] {
		t.Fatal("Kubernetes CIDR change unexpectedly affected infra impact inputs")
	}

	// Nstance uses empty strings, not null, as the managed/existing VPC
	// sentinels. Existing-VPC generation must clear the managed CIDR.
	cfg.Cluster.Providers[0].VPC.ID = "vpc-0123456789abcdef0"
	cfg.Cluster.Providers[0].VPC.V4CIDR = ""
	existingFiles, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster for existing VPC returned error: %v", err)
	}
	existingInfra := fileContents(existingFiles)["podplane.cluster.inputs.infra.tf"]
	for _, want := range []string{`default = "vpc-0123456789abcdef0"`, "variable \"vpc_cidr_ipv4\" {\n  description = \"Managed VPC IPv4 CIDR; changing it may replace networking.\"\n  type = string\n  default = \"\""} {
		if !strings.Contains(existingInfra, want) {
			t.Fatalf("existing-VPC infra inputs missing %q:\n%s", want, existingInfra)
		}
	}
}

// fileContents indexes generated Terraform files by name.
func fileContents(files []File) map[string]string {
	contents := map[string]string{}
	for _, file := range files {
		contents[file.Name] = file.Content
	}
	return contents
}

// TestLoadBalancersValuePreservesTargetPorts verifies listener target-port
// mappings are passed through to Nstance.
func TestLoadBalancersValuePreservesTargetPorts(t *testing.T) {
	provider := clusterconfig.Provider{LoadBalancers: map[string]clusterconfig.LoadBalancer{
		"api": {
			Public:  true,
			Subnets: "public",
			Listeners: []clusterconfig.Listener{
				{Port: 443, TargetPort: 6443, Pool: "control-plane"},
			},
		},
	}}
	got := loadBalancersValue(provider).renderHCL(0)
	if !strings.Contains(got, `port = 443, target_port = 6443`) {
		t.Fatalf("load balancer target-port mapping missing from generated value:\n%s", got)
	}
}

// TestSubnetsValueAssignsUniqueIPv6Netnums verifies auto-generated IPv6
// subnet numbers are unique across roles and availability zones.
func TestSubnetsValueAssignsUniqueIPv6Netnums(t *testing.T) {
	provider := clusterconfig.Provider{Zones: map[string][]clusterconfig.Subnet{
		"us-east-1a": {
			{V4CIDR: "172.18.10.0/28", Services: []string{"nat"}, Public: true},
			{V4CIDR: "172.18.20.0/28", Services: []string{"nstance"}},
			{V4CIDR: "172.18.1.0/24", Pool: "control-plane"},
		},
		"us-east-1b": {
			{V4CIDR: "172.18.2.0/24", Pool: "control-plane"},
		},
	}}

	got := subnetsValue(provider).renderHCL(0)
	for _, want := range []string{"ipv6_netnum = 0", "ipv6_netnum = 1", "ipv6_netnum = 2", "ipv6_netnum = 3"} {
		if count := strings.Count(got, want); count != 1 {
			t.Fatalf("generated subnets contain %q %d times, want once:\n%s", want, count, got)
		}
	}
}

// TestValidateDNSProvidersRejectsUnsupportedTerraformProviders verifies that
// recognizing provider metadata does not advertise Terraform generation.
func TestValidateDNSProvidersRejectsUnsupportedTerraformProviders(t *testing.T) {
	cfg := &clusterconfig.ClusterConfig{Cluster: clusterconfig.Cluster{
		Providers: []clusterconfig.Provider{{Kind: "aws"}},
		Domains: []clusterconfig.Domain{{
			Zone:     "example.com",
			Provider: &clusterconfig.DomainProvider{Kind: "cloudflare"},
		}},
	}}
	err := validateDNSProviders(cfg)
	if err == nil || !strings.Contains(err.Error(), `provider.kind "cloudflare" is not supported by Terraform generation`) {
		t.Fatalf("validateDNSProviders error = %v, want unsupported Terraform provider error", err)
	}

	cfg.Cluster.Domains[0].Provider.Kind = "aws-route53"
	if err := validateDNSProviders(cfg); err != nil {
		t.Fatalf("validateDNSProviders rejected Route53: %v", err)
	}

	cfg.Cluster.Domains[0].Provider = nil
	if err := validateDNSProviders(cfg); err != nil {
		t.Fatalf("validateDNSProviders rejected manual DNS: %v", err)
	}
}

// TestDNSOutputValues distinguishes manual domain and API records from
// provider-managed records.
func TestDNSOutputValues(t *testing.T) {
	cfg := &clusterconfig.ClusterConfig{Cluster: clusterconfig.Cluster{
		Providers: []clusterconfig.Provider{{Kind: "aws"}},
		Domains:   []clusterconfig.Domain{{Zone: "example.com"}},
		Kubernetes: clusterconfig.Kubernetes{
			APIHostname:     "k8s.example.com",
			APILoadBalancer: "api",
		},
	}}
	got := manualDNSRecordsValue(cfg, "network").renderHCL(0)
	for _, want := range []string{`"example.com"`, `"*.example.com"`, `"k8s.example.com"`, `load_balancers["api"].dns_name`} {
		if !strings.Contains(got, want) {
			t.Fatalf("manual DNS output missing %q:\n%s", want, got)
		}
	}

	cfg.Cluster.Domains[0].Provider = &clusterconfig.DomainProvider{Kind: "aws-route53"}
	if got := manualDNSRecordsValue(cfg, "network").renderHCL(0); got != "{}" {
		t.Fatalf("managed DNS output = %s, want empty", got)
	}
	cfg.Cluster.Kubernetes.APIHostname = "k8s.other.example"
	if got := manualDNSRecordsValue(cfg, "network").renderHCL(0); !strings.Contains(got, `"k8s.other.example"`) {
		t.Fatalf("out-of-zone API hostname must remain manual:\n%s", got)
	}

	cfg.Cluster.Domains[0].Provider = nil
	cfg.Cluster.Kubernetes.APIHostname = "example.com"
	cfg.Cluster.Kubernetes.APILoadBalancer = "main"
	if got := manualDNSRecordsValue(cfg, "network").renderHCL(0); strings.Count(got, `"example.com" =`) != 1 {
		t.Fatalf("domain apex and API must have one manual DNS owner:\n%s", got)
	}
}

// TestGenerateAWSClusterTerraformWithoutSeed verifies bare clusters do not
// upload an empty Netsy seed snapshot.
func TestGenerateAWSClusterTerraformWithoutSeed(t *testing.T) {
	cfg := &clusterconfig.ClusterConfig{Cluster: clusterconfig.Cluster{
		ID:     "bare-cluster",
		Name:   "Bare Cluster",
		OIDC:   clusterconfig.OIDC{IssuerURL: "https://auth.example.com"},
		SPIFFE: clusterconfig.SPIFFE{TrustDomain: "k8s.example.com"},
		Secrets: clusterconfig.Secrets{DefaultProvider: "aws-ssm", Providers: map[string]clusterconfig.SecretsProvider{
			"aws-ssm": {Kind: "aws", ObjectType: "ssmparameter"},
		}},
		Kubernetes: clusterconfig.Kubernetes{APIHostname: "k8s.example.com"},
		Pools: map[string]clusterconfig.Pool{
			"control-plane": {Arch: "arm64", InstanceType: "t4g.medium", Size: 1},
		},
		Providers: []clusterconfig.Provider{{
			Kind:    "aws",
			Region:  "us-east-1",
			Account: "123456789012",
			VPC:     clusterconfig.VPC{V4CIDR: "172.18.0.0/16"},
			Zones: map[string][]clusterconfig.Subnet{
				"us-east-1a": {{V4CIDR: "172.18.1.0/24", Pool: "control-plane"}},
			},
		}},
	}}
	files, err := GenerateCluster(filepath.Join(t.TempDir(), "podplane.cluster.jsonc"), cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster returned error: %v", err)
	}
	got := fileContents(files)["podplane.cluster.main.tf"]
	if strings.Contains(got, `resource "podplane_netsy_seed_s3" "cluster"`) {
		t.Fatalf("generated cluster tf unexpectedly contains seed resource:\n%s", got)
	}
	if !strings.Contains(got, `resource "podplane_workload_ca_key" "cluster"`) || !strings.Contains(got, `secrets_provider = "aws-parameter-store"`) {
		t.Fatalf("bare cluster must provision the workload CA key:\n%s", got)
	}
	roles := fileContents(files)["podplane.cluster.roles.tf"]
	if !strings.Contains(roles, `actions = ["ssm:GetParameter"]`) || !strings.Contains(roles, `parameter/bare-cluster/workload-ca-key`) {
		t.Fatalf("bare cluster missing exact SSM plugin grant:\n%s", roles)
	}
}

// TestGenerateAWSClusterTerraformWithVaultDefault verifies an externally
// administered Vault owns its workload CA key and access policy.
func TestGenerateAWSClusterTerraformWithVaultDefault(t *testing.T) {
	cfg := &clusterconfig.ClusterConfig{Cluster: clusterconfig.Cluster{
		ID:     "vault-cluster",
		Name:   "Vault Cluster",
		OIDC:   clusterconfig.OIDC{IssuerURL: "https://auth.example.com"},
		SPIFFE: clusterconfig.SPIFFE{TrustDomain: "k8s.example.com"},
		Secrets: clusterconfig.Secrets{DefaultProvider: "vault", Providers: map[string]clusterconfig.SecretsProvider{
			"vault": {Kind: "vault", Address: "https://vault.example", MountPath: "platform", CACert: "test-ca"},
		}},
		Seed:       clusterconfig.Seed{Name: "platform", Version: "v1.0.0-1", Digest: "sha512:" + strings.Repeat("0", 128)},
		Kubernetes: clusterconfig.Kubernetes{APIHostname: "k8s.example.com"},
		Pools: map[string]clusterconfig.Pool{
			"control-plane": {Arch: "arm64", InstanceType: "t4g.medium", Size: 1},
		},
		Providers: []clusterconfig.Provider{{
			Kind:    "aws",
			Region:  "us-east-1",
			Account: "123456789012",
			VPC:     clusterconfig.VPC{V4CIDR: "172.18.0.0/16"},
			Zones: map[string][]clusterconfig.Subnet{
				"us-east-1a": {{V4CIDR: "172.18.1.0/24", Pool: "control-plane"}},
			},
		}},
	}}
	files, err := GenerateCluster("podplane.cluster.jsonc", cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster returned error: %v", err)
	}
	contents := fileContents(files)
	main := contents["podplane.cluster.main.tf"]
	if strings.Contains(main, `resource "podplane_workload_ca_key" "cluster"`) || strings.Contains(main, `depends_on = [podplane_workload_ca_key.cluster]`) {
		t.Fatalf("Vault cluster Terraform attempts to manage the externally administered workload CA key:\n%s", main)
	}
	if strings.Contains(contents["podplane.cluster.roles.tf"], "podplane_workload_ca_key") {
		t.Fatalf("Vault cluster Terraform contains an AWS workload CA policy:\n%s", contents["podplane.cluster.roles.tf"])
	}
}

// TestGenerateAWSClusterTerraformUsesSecretsProviderRegionInGrant verifies the generated grant region.
func TestGenerateAWSClusterTerraformUsesSecretsProviderRegionInGrant(t *testing.T) {
	cfg := &clusterconfig.ClusterConfig{Cluster: clusterconfig.Cluster{
		ID:     "regional-secrets",
		OIDC:   clusterconfig.OIDC{IssuerURL: "https://auth.example.com"},
		SPIFFE: clusterconfig.SPIFFE{TrustDomain: "k8s.example.com"},
		Secrets: clusterconfig.Secrets{DefaultProvider: "aws-ssm", Providers: map[string]clusterconfig.SecretsProvider{
			"aws-ssm": {Kind: "aws", ObjectType: "ssmparameter", Region: "us-west-2"},
		}},
		Kubernetes: clusterconfig.Kubernetes{APIHostname: "k8s.example.com"},
		Pools: map[string]clusterconfig.Pool{
			"control-plane": {Arch: "arm64", InstanceType: "t4g.medium", Size: 1},
		},
		Providers: []clusterconfig.Provider{{
			Kind:    "aws",
			Account: "123456789012",
			Region:  "us-east-1",
			VPC:     clusterconfig.VPC{V4CIDR: "172.18.0.0/16"},
			Zones: map[string][]clusterconfig.Subnet{
				"us-east-1a": {{V4CIDR: "172.18.1.0/24", Pool: "control-plane"}},
			},
		}},
	}}
	files, err := GenerateCluster("podplane.cluster.jsonc", cfg, testClusterOptions(cfg))
	if err != nil {
		t.Fatalf("GenerateCluster error = %v", err)
	}
	roles := fileContents(files)["podplane.cluster.roles.tf"]
	if !strings.Contains(roles, ":ssm:us-west-2:${local.aws_account_id}:parameter/regional-secrets/workload-ca-key") {
		t.Fatalf("workload CA grant does not use secrets provider region:\n%s", roles)
	}
}

// oidcTrusterConfig decodes a Truster configuration the way oidcconfig.Load
// does, so numbers arrive as float64.
func oidcTrusterConfig(t *testing.T, raw string) map[string]any {
	t.Helper()
	var config map[string]any
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		t.Fatal(err)
	}
	return config
}

// TestGenerateGoogleOIDCTerraform verifies the generated Google Cloud OIDC
// Terraform deploys the pinned Truster module with a GCS backend and Cloud DNS
// records.
func TestGenerateGoogleOIDCTerraform(t *testing.T) {
	cfg := &oidcconfig.Config{OIDC: oidcconfig.OIDC{
		Provider: oidcconfig.Provider{Kind: "google", Project: "demo-project", Region: "australia-southeast1", Zone: "australia-southeast1-b"},
		Hostname: "auth.example.com",
		Domain:   oidcconfig.Domain{Zone: "example.com", Provider: oidcconfig.DomainProvider{Kind: "google", HostedZoneName: "example-com"}},
		Truster: oidcTrusterConfig(t, `{
			"secrets": {"signing_key_name": "projects/demo-project/secrets/signing/versions/latest", "encryption_key_name": "projects/demo-project/secrets/encryption/versions/latest"},
			"user_login_connectors": {"github": {"type": "github", "display_name": "GitHub", "credentials_secret": "projects/demo-project/secrets/connector/versions/latest"}},
			"static_policy": {"default_redirect_uris": ["http://localhost:8000"], "clients": {"example-cluster": {}}}
		}`),
	}}
	files, err := GenerateOIDC(cfg)
	if err != nil {
		t.Fatalf("GenerateOIDC returned error: %v", err)
	}
	contents := fileContents(files)
	assertExpectedTerraform(t, "podplane.oidc.google.main.expected.tf", contents["podplane.oidc.main.tf"])
	if strings.Contains(contents["podplane.oidc.main.tf"], "aws") {
		t.Fatalf("Google OIDC Terraform references AWS:\n%s", contents["podplane.oidc.main.tf"])
	}
	// Same project: include hostnames that alias after punctuation replacement
	// or truncation, and a digit-leading hostname invalid as a bare SA ID.
	seen := map[string]string{}
	for _, hostname := range []string{"auth.example.com", "auth-example.com", "auth.example.net", "123.example.com", strings.Repeat("a", 63) + ".example.com"} {
		cfg.OIDC.Hostname = hostname
		files, err := GenerateOIDC(cfg)
		if err != nil {
			t.Fatal(err)
		}
		generated := fileContents(files)["podplane.oidc.main.tf"]
		match := regexp.MustCompile(`name_prefix\s*=\s*"([^"]+)"`).FindStringSubmatch(generated)
		if len(match) != 2 || !regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`).MatchString(match[1]) {
			t.Fatalf("invalid Google service-account prefix for %s: %v", hostname, match)
		}
		name := match[1]
		if other, exists := seen[name]; exists {
			t.Fatalf("%s and %s share Google resource name %s", hostname, other, name)
		}
		seen[name] = hostname
		if !regexp.MustCompile(`name\s*=\s*"` + name + `"`).MatchString(generated) {
			t.Fatalf("network name does not match module prefix %s", name)
		}
		cfg.OIDC.Hostname = strings.ToUpper(hostname)
		again, err := GenerateOIDC(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := regexp.MustCompile(`name_prefix\s*=\s*"([^"]+)"`).FindStringSubmatch(fileContents(again)["podplane.oidc.main.tf"]); len(got) != 2 || got[1] != name {
			t.Fatalf("hostname case changed deployment identity: %v", got)
		}
		awsConfig := *cfg
		awsConfig.OIDC.Provider = oidcconfig.Provider{Kind: "aws", Region: "us-east-1"}
		awsConfig.OIDC.Domain = oidcconfig.Domain{}
		awsFiles, err := GenerateOIDC(&awsConfig)
		if err != nil {
			t.Fatal(err)
		}
		awsGenerated := fileContents(awsFiles)["podplane.oidc.main.tf"]
		for _, want := range []string{
			`name_prefix = "` + name + `"`,
			`Name = "` + name + `-vpc"`,
			`Name = "` + name + `-igw"`,
			`Name = "` + name + `-rt"`,
		} {
			if !strings.Contains(awsGenerated, want) {
				t.Fatalf("AWS names differ from Google for %s: missing %s", hostname, want)
			}
		}
	}
}

// TestGenerateAWSOIDCTerraform verifies the generated AWS OIDC Terraform
// passes the whole Truster configuration to the pinned module unchanged,
// including settings Podplane does not model, numbers, and strings that look
// like Terraform templates.
func TestGenerateAWSOIDCTerraform(t *testing.T) {
	cfg := &oidcconfig.Config{OIDC: oidcconfig.OIDC{
		Provider: oidcconfig.Provider{Kind: "aws", Region: "us-east-1", Account: "123456789012"},
		Hostname: "https://auth.example.com",
		Domain:   oidcconfig.Domain{Zone: "example.com", Provider: oidcconfig.DomainProvider{Kind: "aws"}},
		Truster: oidcTrusterConfig(t, `{
			"access_token_ttl": "10m",
			"secrets": {"signing_key_name": "arn:signing", "encryption_key_name": "arn:encryption"},
			"user_login_connectors": {
				"google": {"type": "google", "display_name": "Google", "credentials_secret": "arn:connector"},
				"email": {"type": "email", "display_name": "Email ${not-a-template}"}
			},
			"email": {
				"otp_secret_name": "arn:otp",
				"smtp": {"host": "smtp.example.com", "port": 587, "from_address": "auth@example.com"}
			},
			"static_policy": {
				"default_redirect_uris": ["http://localhost:8000"],
				"clients": {"example-cluster": {"user_group_mapping": "production"}},
				"user_group_mappings": {"production": {"ops@example.com": ["admins"]}},
				"trust_policies": {"ci": {"issuer": "https://token.actions.githubusercontent.com", "groups": ["deployers"]}}
			}
		}`),
	}}
	files, err := GenerateOIDC(cfg)
	if err != nil {
		t.Fatalf("GenerateOIDC returned error: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("len(files) = %d, want 3", len(files))
	}
	contents := fileContents(files)
	for _, name := range []string{
		"podplane.oidc.main.tf",
		"podplane.oidc.variables.tf",
		"podplane.oidc.outputs.tf",
	} {
		if _, ok := contents[name]; !ok {
			t.Fatalf("generated files missing %s: %#v", name, files)
		}
	}
	assertExpectedTerraform(t, "podplane.oidc.main.expected.tf", contents["podplane.oidc.main.tf"])
	assertExpectedTerraform(t, "podplane.oidc.variables.expected.tf", contents["podplane.oidc.variables.tf"])
	assertExpectedTerraform(t, "podplane.oidc.outputs.expected.tf", contents["podplane.oidc.outputs.tf"])
	got := contents["podplane.oidc.main.tf"]
	for _, want := range []string{
		`source = "truster-dev/truster/aws"`,
		`version = "` + TrusterModuleVersion + `"`,
		`oidc_addr = "auth.example.com"`,
		`"port" = 587`,
		`"display_name" = "Email $${not-a-template}"`,
		`"issuer" = "https://token.actions.githubusercontent.com"`,
		`"ops@example.com" = ["admins"]`,
		`resource "aws_route53_record" "oidc_ipv4"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("generated OIDC tf missing %q:\n%s", want, got)
		}
	}
}

// assertExpectedTerraform compares generated Terraform with a testdata file.
func assertExpectedTerraform(t *testing.T, name string, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_TFGEN_EXPECTED") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != got {
		t.Fatalf("%s mismatch\nwant:\n%s\ngot:\n%s", name, raw, got)
	}
}

// TestWriteClusterSupportDirectory checks generated manifests and the editor schema.
func TestWriteClusterSupportDirectory(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "cluster.jsonc")
	cfg := sampleClusterConfig()
	opts := testClusterOptions(cfg)
	if err := WriteCluster(configPath, cfg, opts); err != nil {
		t.Fatal(err)
	}
	for _, manifest := range opts.VMConfigManifests {
		content, err := os.ReadFile(filepath.Join(dir, ".podplane", manifest.Filename))
		if err != nil || !bytes.Equal(content, manifest.JSON) {
			t.Fatalf("generated manifest %s: %v", manifest.Filename, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".podplane/cluster-schema.json")); err != nil {
		t.Fatal(err)
	}
}

// TestWriteFilesPreservesCustomTF verifies managed writes do not alter custom
// Terraform files.
func TestWriteFilesPreservesCustomTF(t *testing.T) {
	dir := t.TempDir()
	customPath := filepath.Join(dir, "custom.tf")
	if err := os.WriteFile(customPath, []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(dir, []File{
		{Name: "podplane.cluster.main.tf", Content: "locals {\n  short = 1\n  longer = 2\n}\n", Type: FileTypeTerraform},
		{Name: ".podplane/vmconfig_knc_debian-13_arm64.json", Content: "{}\n", Type: FileTypeJSON},
	}); err != nil {
		t.Fatalf("WriteFiles returned error: %v", err)
	}
	custom, err := os.ReadFile(customPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(custom) != "custom" {
		t.Fatalf("custom file changed: %q", custom)
	}
	terraformed, err := os.ReadFile(filepath.Join(dir, "podplane.cluster.main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if formatted := hclwrite.Format(terraformed); !bytes.Equal(formatted, terraformed) {
		t.Fatalf("generated Terraform is not canonically formatted:\n%s", terraformed)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".podplane/vmconfig_knc_debian-13_arm64.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}\n" {
		t.Fatalf("raw manifest = %q, want unmodified JSON", raw)
	}
}

// TestTerraformDependencyRootUsesClusterRequirements verifies dependency roots share cluster constraints.
func TestTerraformDependencyRootUsesClusterRequirements(t *testing.T) {
	got := TerraformDependencyRoot("")
	for _, want := range []string{
		`source = "hashicorp/aws"`,
		`source = "hashicorp/google"`,
		`source = "podplane/podplane"`,
		`source = "nstance-dev/nstance/aws//modules/cluster"`,
		`source = "nstance-dev/nstance/aws//modules/account"`,
		`source = "nstance-dev/nstance/aws//modules/network"`,
		`source = "nstance-dev/nstance/aws//modules/shard"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("dependency root missing %q:\n%s", want, got)
		}
	}
}

// TestTerraformDependencyRootCanPinModuleVersion verifies recovery roots request an exact module version.
func TestTerraformDependencyRootCanPinModuleVersion(t *testing.T) {
	got := TerraformDependencyRoot("2.0.1")
	if strings.Count(got, `version = "2.0.1"`) != 8 {
		t.Fatalf("dependency root did not pin all module versions:\n%s", got)
	}
}

// TestNstanceModuleSourceIsLocal verifies generated clusters use the shared module cache.
func TestNstanceModuleSourceIsLocal(t *testing.T) {
	got := nstanceModuleSource(ClusterOptions{NstanceModuleDir: "../../cache/deps/tf/modules/nstance/2.0.1"}, "cluster")
	if got != "../../cache/deps/tf/modules/nstance/2.0.1/modules/cluster" {
		t.Fatalf("nstanceModuleSource = %q", got)
	}
}

// TestGenerateClusterDiskSize checks both clouds preserve disk overrides and defaults.
func TestGenerateClusterDiskSize(t *testing.T) {
	for _, kind := range []string{"aws", "google"} {
		t.Run(kind, func(t *testing.T) {
			cfg, err := clusterconfig.NewDraftConfig(kind)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "google" {
				cfg.Cluster.Providers[0].Project = "example-project"
				secrets := cfg.Cluster.Secrets.Providers[cfg.Cluster.Secrets.DefaultProvider]
				secrets.ProjectID = "example-project"
				cfg.Cluster.Secrets.Providers[cfg.Cluster.Secrets.DefaultProvider] = secrets
			}
			opts := testClusterOptions(cfg)
			for _, size := range []int{0, 64} {
				pool := cfg.Cluster.Pools["control-plane"]
				pool.DiskSize = size
				cfg.Cluster.Pools["control-plane"] = pool
				files, err := GenerateCluster(filepath.Join(t.TempDir(), "cluster.jsonc"), cfg, opts)
				if err != nil {
					t.Fatalf("disk_size %d: %v", size, err)
				}
				got := fileContents(files)["podplane.cluster.main.tf"]
				field := "VolumeSize = "
				if kind == "google" {
					field = "DiskSizeGb = "
				}
				if size == 0 && strings.Contains(got, field) || size == 64 && !strings.Contains(got, field+"64") {
					t.Fatalf("disk_size %d: incorrect %s setting in generated Terraform:\n%s", size, field, got)
				}
			}
		})
	}
}

// TestWriteClusterRejectsUnsupportedInputsWithoutWriting checks generation failures leave existing files intact.
func TestWriteClusterRejectsUnsupportedInputsWithoutWriting(t *testing.T) {
	for _, feature := range []string{"mixed-pools", "dns-provider", "missing-manifest"} {
		t.Run(feature, func(t *testing.T) {
			cfg, err := clusterconfig.NewDraftConfig("aws")
			if err != nil {
				t.Fatal(err)
			}
			p := &cfg.Cluster.Providers[0]
			var want string
			switch feature {
			case "mixed-pools":
				cfg.Cluster.Pools["ingress"] = cfg.Cluster.Pools["control-plane"]
				p.Zones["us-east-1a"] = append(p.Zones["us-east-1a"], clusterconfig.Subnet{V4CIDR: "172.18.2.0/26", Pool: "ingress"})
				p.LoadBalancers = map[string]clusterconfig.LoadBalancer{"main": {Public: true, Subnets: "public", Listeners: []clusterconfig.Listener{
					{Port: 443, Pool: "ingress"}, {Port: 6443, Pool: "control-plane"},
				}}}
				want = `load balancer "main" listeners must share one pool`
			case "dns-provider":
				cfg.Cluster.Domains = []clusterconfig.Domain{{Zone: "example.com", Provider: &clusterconfig.DomainProvider{Kind: "cloudflare"}}}
				p.LoadBalancers = map[string]clusterconfig.LoadBalancer{"main": {Public: true, Subnets: "public", Listeners: []clusterconfig.Listener{{Port: 443, Pool: "control-plane"}}}}
				want = `provider.kind "cloudflare" is not supported by Terraform generation`
			case "missing-manifest":
				want = "missing vmconfig manifest nst/arm64"
			}
			if err := clusterconfig.Validate(cfg); err != nil {
				t.Fatalf("invalid test fixture: %v", err)
			}
			opts := testClusterOptions(cfg)
			if feature == "missing-manifest" {
				opts.VMConfigManifests = opts.VMConfigManifests[:1]
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "podplane.cluster.main.tf")
			if err := os.WriteFile(path, []byte("existing stack"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteCluster(filepath.Join(dir, "cluster.jsonc"), cfg, opts); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("WriteCluster error = %v, want %q", err, want)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != "existing stack" {
				t.Fatalf("existing stack was changed: %q, %v", got, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("generation wrote unsupported files: %v, %v", entries, err)
			}
		})
	}
}
