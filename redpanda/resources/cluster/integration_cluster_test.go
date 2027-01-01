//go:build integration

// Copyright 2026 Redpanda Data, Inc.
//
//    Licensed under the Apache License, Version 2.0 (the "License");
//    you may not use this file except in compliance with the License.
//    You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//    Unless required by applicable law or agreed to in writing, software
//    distributed under the License is distributed on an "AS IS" BASIS,
//    WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//    See the License for the specific language governing permissions and
//    limitations under the License.

package cluster_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"buf.build/gen/go/redpandadata/cloud/grpc/go/redpanda/api/controlplane/v1/controlplanev1grpc"
	controlplanev1 "buf.build/gen/go/redpandadata/cloud/protocolbuffers/go/redpanda/api/controlplane/v1"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/redpanda-data/terraform-provider-redpanda/internal/provider"
	"github.com/redpanda-data/terraform-provider-redpanda/internal/testutil/integration"
	"github.com/redpanda-data/terraform-provider-redpanda/internal/testutil/mock"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// TestIntegration_Cluster exercises redpanda_cluster (dedicated AWS variant) against
// the bufconn fake. Cluster's configurable surface is overwhelmingly
// RequiresReplace; the scenario is Create → no-op re-plan → refresh →
// implicit destroy. BYOC/BYOVPC variants are not covered at this tier.
func TestIntegration_Cluster(t *testing.T) {
	t.Setenv("REDPANDA_TF_ACCEPTANCE_TEST_MODE", "1")

	srv := mock.New(t)
	factories := map[string]func() (tfprotov6.ProviderServer, error){
		"redpanda": provider.NewMuxedServer(context.Background(), "pre", "test",
			provider.WithProviderOption(redpanda.WithDialer(srv.Dialer()...)),
			provider.WithProviderOption(redpanda.WithSkipAuth()),
		),
	}

	const addr = "redpanda_cluster.test"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: mockClusterConfig(),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "name", "tfrp-mock-cluster"),
					resource.TestCheckResourceAttr(addr, "cloud_provider", "aws"),
					resource.TestCheckResourceAttr(addr, "region", "us-east-1"),
					resource.TestCheckResourceAttr(addr, "cluster_type", "dedicated"),
					resource.TestCheckResourceAttr(addr, "connection_type", "public"),
					resource.TestCheckResourceAttr(addr, "throughput_tier", "tier-1-aws-v3-arm"),
					resource.TestCheckResourceAttrSet(addr, "id"),
					resource.TestCheckResourceAttrSet(addr, "cluster_api_url"),
					resource.TestCheckResourceAttrSet(addr, "current_redpanda_version"),
					// connections[] is ALWAYS projected on read, legacy
					// clusters included (cloudv2 mapper.go): one SASL entry of
					// the cluster's connection type, endpoint mirroring the
					// deprecated seed_brokers/url fields. The surrounding
					// ExpectEmptyPlan proves the projection causes no drift.
					resource.TestCheckResourceAttr(addr, "kafka_api.connections.#", "1"),
					resource.TestCheckResourceAttr(addr, "kafka_api.connections.0.type", "public"),
					resource.TestCheckResourceAttr(addr, "kafka_api.connections.0.auth.mode", "sasl"),
					resource.TestCheckResourceAttr(addr, "kafka_api.connections.0.endpoint", "mock-broker-0.mock.redpanda.cloud:9092"),
					resource.TestCheckResourceAttr(addr, "http_proxy.connections.#", "1"),
					resource.TestCheckResourceAttr(addr, "http_proxy.connections.0.endpoint", "https://mock.http-proxy.redpanda.cloud"),
					resource.TestCheckResourceAttr(addr, "schema_registry.connections.#", "1"),
				),
			},
			{
				Config: mockClusterConfig(),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(addr, plancheck.ResourceActionNoop),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			{
				RefreshState: true,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "name", "tfrp-mock-cluster"),
					resource.TestCheckResourceAttrSet(addr, "id"),
				),
			},
		},
	})
}

func mockClusterConfig() string {
	return `
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cluster-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cluster-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = "tfrp-mock-cluster"
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true
}
`
}

const clusterAddr = "redpanda_cluster.test"

// clusterSetup returns a fresh mock server and provider factories.
func clusterSetup(t *testing.T) (srv *mock.Server, factories map[string]func() (tfprotov6.ProviderServer, error)) {
	t.Helper()
	return integration.Setup(t)
}

// awsDedicatedConfig returns the AWS dedicated baseline HCL with the given
// cluster name and optional extra cluster body lines. The HCL always includes
// allow_deletion=true so implicit destroy at end-of-TestCase succeeds.
func awsDedicatedConfig(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true%s
}
`, name, body)
}

// azureDedicatedConfig returns the Azure dedicated baseline HCL with the given
// cluster name and optional extra cluster body lines. The fake does not enforce
// cloud-specific requirements, so this mirrors awsDedicatedConfig with the
// azure provider/region/tier.
func azureDedicatedConfig(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "azure"
  region            = "eastus"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "azure"
  region            = "eastus"
  zones             = ["eastus-az1"]
  throughput_tier   = "tier-1-azure-v3-x86"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true%s
}
`, name, body)
}

// gcpDedicatedConfig returns the GCP dedicated baseline HCL.
func gcpDedicatedConfig(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  zones             = ["us-central1-a"]
  throughput_tier   = "tier-1-gcp-um4g"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true%s
}
`, name, body)
}

// awsBYOCConfig returns the AWS BYOC baseline HCL: a Redpanda-managed network
// (cidr_block, no customer-managed resources) under a BYOC cluster without them.
// The control plane refuses a cluster whose customer-managed resources disagree
// with its network's, so the two must stay paired.
func awsBYOCConfig(name string) string {
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "byoc"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "byoc"
  connection_type   = "private"
  allow_deletion    = true
}
`, name)
}

// azureBYOCConfig returns the Azure BYOC baseline HCL, paired like
// awsBYOCConfig: a Redpanda-managed network under a BYOC cluster without
// customer-managed resources. Azure is the only provider whose byoc plugin
// preflight can fail, so tests that script a failing preflight use it.
func azureBYOCConfig(name string) string {
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "azure"
  region            = "eastus"
  cluster_type      = "byoc"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "azure"
  region            = "eastus"
  zones             = ["eastus-az1"]
  throughput_tier   = "tier-1-azure-v3-x86"
  cluster_type      = "byoc"
  connection_type   = "private"
  allow_deletion    = true
}
`, name)
}

// awsBYOVPCOpts configures awsBYOVPCConfig. rpsql gates both the top-level
// rpsql block and the rpsql_* CMR leaves: the control plane clears rpsql CMR
// when Redpanda SQL is disabled, so they are only realistic together. Blank
// ARN fields fall back to their default.
type awsBYOVPCOpts struct {
	name         string
	clusterSGARN string // immutable cluster_security_group.arn (RequiresReplace)
	connectSGARN string // redpanda_connect_security_group.arn (freely in-place updatable)
	rpsql        bool   // enable Redpanda SQL and emit the rpsql_* CMR leaves
	rpsqlSGARN   string // rpsql_security_group.arn (immutable while rpsql enabled)
	omitRpsqlCMR bool   // with rpsql: suppress the rpsql_* CMR leaves (invalid; pins the CP rejection)
	// rpsqlDisabled with rpsql writes rpsql = { enabled = false } alongside the
	// rpsql_* CMR leaves, a combination the control plane clears.
	rpsqlDisabled bool
	// omitRpsqlBlock with rpsql keeps the rpsql_* CMR leaves but leaves the
	// rpsql block itself out of the config.
	omitRpsqlBlock     bool
	connectProfileARN  string // redpanda_connect_node_group_instance_profile.arn
	omitConnectSG      bool   // drop redpanda_connect_security_group
	omitConnectProfile bool   // drop redpanda_connect_node_group_instance_profile
	omitCMR            bool   // drop the whole customer_managed_resources block
}

func awsBYOVPCConfig(o awsBYOVPCOpts) string {
	clusterSG := orDefault(o.clusterSGARN, "arn:aws:ec2:us-east-1:123456789012:security-group/sg-cluster")
	connectSG := orDefault(o.connectSGARN, "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-connect")
	connectProfile := orDefault(o.connectProfileARN, "arn:aws:iam::123456789012:instance-profile/tfrp-rp-connect-ng")
	var connectLines []string
	if !o.omitConnectProfile {
		connectLines = append(connectLines, fmt.Sprintf("      redpanda_connect_node_group_instance_profile = { arn = %q }", connectProfile))
	}
	if !o.omitConnectSG {
		connectLines = append(connectLines, fmt.Sprintf("      redpanda_connect_security_group          = { arn = %q }", connectSG))
	}
	connectSGLine := strings.Join(connectLines, "\n")
	rpsqlBlock, rpsqlCMR := "", ""
	if o.rpsql {
		rpsqlSG := orDefault(o.rpsqlSGARN, "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rpsql")
		rpsqlBlock = "\n  rpsql             = { enabled = true }"
		if o.rpsqlDisabled {
			rpsqlBlock = "\n  rpsql             = { enabled = false }"
		}
		if o.omitRpsqlBlock {
			rpsqlBlock = ""
		}
		if !o.omitRpsqlCMR {
			rpsqlCMR = fmt.Sprintf(`
      rpsql_cloud_storage_bucket               = { arn = "arn:aws:s3:::tfrp-rpsql-storage" }
      rpsql_node_group_instance_profile        = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-rpsql-ng" }
      rpsql_security_group                     = { arn = %q }`, rpsqlSG)
		}
	}
	cmr := awsBYOVPCClusterCMR(o, clusterSG, connectSGLine, rpsqlCMR)
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "byoc"
  customer_managed_resources = {
    aws = {
      management_bucket = { arn = "arn:aws:s3:::tfrp-bv-mgmt" }
      dynamodb_table    = { arn = "arn:aws:dynamodb:us-east-1:123456789012:table/tfrp-bv-ddb" }
      vpc               = { arn = "arn:aws:ec2:us-east-1:123456789012:vpc/vpc-0abc1234def56789a" }
      private_subnets   = { arns = ["arn:aws:ec2:us-east-1:123456789012:subnet/subnet-0abc1234def56789a"] }
    }
  }
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "byoc"
  connection_type   = "private"
  allow_deletion    = true%s%s
}
`, o.name, rpsqlBlock, cmr)
}

func awsBYOVPCClusterCMR(o awsBYOVPCOpts, clusterSG, connectSGLine, rpsqlCMR string) string {
	if o.omitCMR {
		return ""
	}
	return fmt.Sprintf(`
  customer_managed_resources = {
    aws = {
      agent_instance_profile                   = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-agent" }
      cloud_storage_bucket                     = { arn = "arn:aws:s3:::tfrp-cloud-storage" }
      cluster_security_group                   = { arn = %q }
      connectors_node_group_instance_profile   = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-connectors-ng" }
      connectors_security_group                = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-connectors" }
      k8s_cluster_role                         = { arn = "arn:aws:iam::123456789012:role/tfrp-k8s-cluster" }
      node_security_group                      = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-nodes" }
      permissions_boundary_policy              = { arn = "arn:aws:iam::123456789012:policy/tfrp-permissions-boundary" }
      redpanda_agent_security_group            = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-agent" }
%s
      redpanda_node_group_instance_profile     = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-rp-ng" }
      redpanda_node_group_security_group       = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-ng" }
      utility_node_group_instance_profile      = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-utility-ng" }
      utility_security_group                   = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-utility" }%s
    }
  }`, clusterSG, connectSGLine, rpsqlCMR)
}

// orDefault returns v when non-empty, else def.
func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// gcpBYOVPCOpts configures gcpBYOVPCConfig. rpsql gates both the top-level rpsql
// block and the rpsql_* CMR leaves (the control plane clears rpsql CMR when
// Redpanda SQL is disabled). pscNat, when non-empty, sets the in-place-updatable
// psc_nat_subnet_name; empty omits it (stays null). Blank fields fall back to
// their default.
type gcpBYOVPCOpts struct {
	name         string
	subnetName   string // immutable subnet.name (RequiresReplace)
	pscNat       string // psc_nat_subnet_name (freely in-place updatable); "" omits it
	rpsql        bool   // enable Redpanda SQL and emit the rpsql_* CMR leaves
	rpsqlSAEmail string // rpsql_service_account.email (immutable while rpsql enabled)
	// rpsqlDisabled writes rpsql = { enabled = false }; with rpsql it keeps the
	// rpsql_* CMR leaves, a combination the control plane clears.
	rpsqlDisabled bool
	omitRpsqlSA   bool   // with rpsql: drop rpsql_service_account alone
	tags          string // raw tags HCL, e.g. `tags = { env = "dev" }`; "" omits it
	// Redpanda Connect, Connect API and Operator service account emails; ""
	// omits the block.
	connectSAEmail    string
	connectAPISAEmail string
	operatorSAEmail   string
	omitCMR           bool // drop the whole customer_managed_resources block
	// omitRpsqlBlock with rpsql keeps the rpsql_* CMR leaves but leaves the
	// rpsql block itself out of the config.
	omitRpsqlBlock bool
	// withPlainNetwork adds a BYOC network without customer-managed resources;
	// onPlainNetwork also points the cluster at it.
	withPlainNetwork bool
	onPlainNetwork   bool
	// withOtherCMRNetwork adds a second network that has customer-managed
	// resources of its own; onOtherCMRNetwork also points the cluster at it.
	withOtherCMRNetwork bool
	onOtherCMRNetwork   bool
}

func gcpBYOVPCConfig(o gcpBYOVPCOpts) string {
	subnetName := orDefault(o.subnetName, "tfrp-subnet-a")
	extra := ""
	if o.pscNat != "" {
		extra += fmt.Sprintf("\n      psc_nat_subnet_name   = %q", o.pscNat)
	}
	for _, sa := range []struct{ attr, email string }{
		{"redpanda_connect_api_service_account", o.connectAPISAEmail},
		{"redpanda_connect_service_account", o.connectSAEmail},
		{"redpanda_operator_service_account", o.operatorSAEmail},
	} {
		if sa.email != "" {
			extra += fmt.Sprintf("\n      %s = { email = %q }", sa.attr, sa.email)
		}
	}
	rpsqlBlock := ""
	if o.tags != "" {
		rpsqlBlock += "\n  " + o.tags
	}
	switch {
	case o.omitRpsqlBlock:
	case o.rpsqlDisabled:
		rpsqlBlock += "\n  rpsql             = { enabled = false }"
	case o.rpsql:
		rpsqlBlock += "\n  rpsql             = { enabled = true }"
	}
	if o.rpsql {
		rpsqlSA := orDefault(o.rpsqlSAEmail, "rpsql@tfrp-proj.iam.gserviceaccount.com")
		rpsqlSALine := fmt.Sprintf("      rpsql_service_account       = { email = %q }", rpsqlSA)
		if o.omitRpsqlSA {
			rpsqlSALine = ""
		}
		extra += fmt.Sprintf(`
      rpsql_api_service_account   = { email = "rpsql-api@tfrp-proj.iam.gserviceaccount.com" }
%s
      rpsql_cloud_storage_bucket  = { name = "tfrp-rpsql-storage" }
      rpsql_secret_manager_prefix = "tfrp-rpsql-"`, rpsqlSALine)
	}
	cmr := gcpBYOVPCClusterCMR(o, subnetName, extra)
	network, plainNetwork := "test", ""
	if o.withPlainNetwork || o.onPlainNetwork {
		plainNetwork = gcpPlainNetwork
	}
	if o.onPlainNetwork {
		network = "plain"
	}
	if o.withOtherCMRNetwork || o.onOtherCMRNetwork {
		plainNetwork += gcpOtherCMRNetwork
	}
	if o.onOtherCMRNetwork {
		network = "other"
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  cluster_type      = "byoc"
  customer_managed_resources = {
    gcp = {
      network_name       = "tfrp-bv-net"
      network_project_id = "tfrp-bv-proj"
      management_bucket  = { name = "tfrp-bv-bkt" }
    }
  }
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.%s.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  zones             = ["us-central1-a"]
  throughput_tier   = "tier-1-gcp-um4g"
  cluster_type      = "byoc"
  connection_type   = "private"
  allow_deletion    = true%s%s
}
%s`, o.name, network, rpsqlBlock, cmr, plainNetwork)
}

// gcpPlainNetwork is a GCP BYOC network without customer-managed resources,
// the only kind a cluster without customer_managed_resources can sit on.
const gcpPlainNetwork = `
resource "redpanda_network" "plain" {
  name              = "tfrp-mock-cl-net-plain"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  cluster_type      = "byoc"
  cidr_block        = "10.10.0.0/20"
}
`

// gcpOtherCMRNetwork is a second GCP BYOVPC network, whose clusters need
// customer-managed resources just as the first one's do.
const gcpOtherCMRNetwork = `
resource "redpanda_network" "other" {
  name              = "tfrp-mock-cl-net-other"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  cluster_type      = "byoc"
  customer_managed_resources = {
    gcp = {
      network_name       = "tfrp-bv-net-other"
      network_project_id = "tfrp-bv-proj"
      management_bucket  = { name = "tfrp-bv-bkt-other" }
    }
  }
}
`

func gcpBYOVPCClusterCMR(o gcpBYOVPCOpts, subnetName, extra string) string {
	if o.omitCMR {
		return ""
	}
	return fmt.Sprintf(`
  customer_managed_resources = {
    gcp = {
      agent_service_account     = { email = "agent@tfrp-proj.iam.gserviceaccount.com" }
      connector_service_account = { email = "connector@tfrp-proj.iam.gserviceaccount.com" }
      console_service_account   = { email = "console@tfrp-proj.iam.gserviceaccount.com" }
      gke_service_account       = { email = "gke@tfrp-proj.iam.gserviceaccount.com" }
      redpanda_cluster_service_account = { email = "redpanda@tfrp-proj.iam.gserviceaccount.com" }
      subnet = {
        name                          = %q
        k8s_master_ipv4_range         = "172.16.0.0/28"
        secondary_ipv4_range_pods     = { name = "pods-range" }
        secondary_ipv4_range_services = { name = "svc-range" }
      }
      tiered_storage_bucket       = { name = "tfrp-tiered-bucket" }%s
    }
  }`, subnetName, extra)
}

// twoRGConfig declares two resource_groups; rgLabel selects which one the
// cluster binds to ("rg1" or "rg2"). Used by C5.
func twoRGConfig(name, rgLabel string) string {
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "rg1" {
  name = "tfrp-mock-cl-rg-1"
}

resource "redpanda_resource_group" "rg2" {
  name = "tfrp-mock-cl-rg-2"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.rg1.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.%s.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true
}
`, name, rgLabel)
}

// awsDedicatedConfigWith returns the AWS dedicated baseline HCL with the named
// fields substituted. It exists to avoid HCL duplicate-attribute errors that
// would occur if the caller used awsDedicatedConfig's variadic extra to "override"
// a field that the template already declares.
func awsDedicatedConfigWith(name, throughputTier, connectionType, region string, zones []string, extra ...string) string {
	zonesHCL := `["` + zones[0] + `"`
	for _, z := range zones[1:] {
		zonesHCL += `, "` + z + `"`
	}
	zonesHCL += `]`

	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = %q
  zones             = %s
  throughput_tier   = %q
  cluster_type      = "dedicated"
  connection_type   = %q
  allow_deletion    = true%s
}
`, name, region, zonesHCL, throughputTier, connectionType, body)
}

// awsDedicatedConfigBYOC returns the AWS dedicated baseline HCL with cluster_type
// and connection_type overridden. Used by C7.
func awsDedicatedConfigBYOC(name string) string {
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "byoc"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "byoc"
  connection_type   = "private"
  allow_deletion    = true
}
`, name)
}

// twoNetConfig declares two networks; netLabel selects which one the cluster
// binds to ("net1" or "net2"). Used by C3.
func twoNetConfig(name, netLabel string) string {
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "net1" {
  name              = "tfrp-mock-cl-net-1"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_network" "net2" {
  name              = "tfrp-mock-cl-net-2"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.1.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.%s.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true
}
`, name, netLabel)
}

// --- Class A: Cloud-provider variant baselines ---

// TestIntegration_Cluster_CreateAndRefresh_AWS_Dedicated creates and no-op re-applies
// the AWS dedicated variant. Asserts key top-level, optional, and computed-only
// leaves. idPreserved across both steps validates UseStateForUnknown on id
// (regression guard against id reverting to Unknown post-refresh).
func TestIntegration_Cluster_CreateAndRefresh_AWS_Dedicated(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-a1"
	cfg := awsDedicatedConfig(name,
		`redpanda_node_count = 3`,
		`tags = { env = "test" }`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("aws")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("public")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("region"), knownvalue.StringExact("us-east-1")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("throughput_tier"), knownvalue.StringExact("tier-1-aws-v3-arm")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("dedicated")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("zones"), knownvalue.ListExact([]knownvalue.Check{
					knownvalue.StringExact("use1-az1"),
				})),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("redpanda_node_count"), knownvalue.Int32Exact(3)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags").AtMapKey("env"), knownvalue.StringExact("test")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("state"), knownvalue.StringExact("STATE_READY")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_api_url"), knownvalue.StringExact("bufnet")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("current_redpanda_version"), knownvalue.StringExact("24.3.1")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("desired_redpanda_version"), knownvalue.StringExact("24.3.1")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("seed_brokers"),
					knownvalue.ListExact([]knownvalue.Check{
						knownvalue.StringExact("mock-broker-0.mock.redpanda.cloud:9092"),
					})),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("http_proxy").AtMapKey("url"), knownvalue.StringExact("https://mock.http-proxy.redpanda.cloud")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("schema_registry").AtMapKey("url"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("redpanda_console").AtMapKey("url"), knownvalue.StringExact("https://mock.console.redpanda.cloud")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("prometheus").AtMapKey("url"), knownvalue.StringExact("https://mock.prometheus.redpanda.cloud")),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("state"), knownvalue.StringExact("STATE_READY")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_api_url"), knownvalue.StringExact("bufnet")),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_CreateAndRefresh_GCP_Dedicated creates and no-op re-applies
// the GCP dedicated variant. Validates that AWSZoneIDValidator is cloud-provider-gated
// (GCP zones are accepted when cloud_provider="gcp").
func TestIntegration_Cluster_CreateAndRefresh_GCP_Dedicated(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-a2"
	cfg := gcpDedicatedConfig(name,
		`redpanda_node_count = 3`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("gcp")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("region"), knownvalue.StringExact("us-central1")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("zones"), knownvalue.ListExact([]knownvalue.Check{
					knownvalue.StringExact("us-central1-a"),
				})),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("throughput_tier"), knownvalue.StringExact("tier-1-gcp-um4g")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("dedicated")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("state"), knownvalue.StringExact("STATE_READY")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_api_url"), knownvalue.StringExact("bufnet")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("current_redpanda_version"), knownvalue.StringExact("24.3.1")),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("gcp")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_CreateAndRefresh_AWS_BYOC creates and no-op re-applies the
// AWS BYOC variant. The agent phases themselves are pinned by
// TestIntegration_Cluster_BYOC_AgentApplyAndDestroy.
func TestIntegration_Cluster_CreateAndRefresh_AWS_BYOC(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-a3"
	cfg := awsBYOCConfig(name)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("aws")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("byoc")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("state"), knownvalue.StringExact("STATE_READY")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_api_url"), knownvalue.StringExact("bufnet")),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("byoc")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_CreateAndRefresh_AWS_BYOVPC creates and no-op re-applies
// the AWS BYOVPC variant with a full customer_managed_resources.aws block.
func TestIntegration_Cluster_CreateAndRefresh_AWS_BYOVPC(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name  = "tfrp-mock-cl-a4"
		sgARN = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-cluster"
	)
	cfg := awsBYOVPCConfig(awsBYOVPCOpts{name: name, clusterSGARN: sgARN, rpsql: true})

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("aws")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("byoc")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("agent_instance_profile").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:iam::123456789012:instance-profile/tfrp-agent")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("cloud_storage_bucket").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:s3:::tfrp-cloud-storage")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("cluster_security_group").AtMapKey("arn"),
					knownvalue.StringExact(sgARN)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("k8s_cluster_role").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:iam::123456789012:role/tfrp-k8s-cluster")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("permissions_boundary_policy").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:iam::123456789012:policy/tfrp-permissions-boundary")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("rpsql_node_group_instance_profile").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:iam::123456789012:instance-profile/tfrp-rpsql-ng")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("rpsql_cloud_storage_bucket").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:s3:::tfrp-rpsql-storage")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("rpsql_security_group").AtMapKey("arn"),
					knownvalue.StringExact("arn:aws:ec2:us-east-1:123456789012:security-group/sg-rpsql")),
				// Read-only endpoint block, populated by the server (the fake
				// returns its bufconn address).
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("dataplane_api").AtMapKey("url"), knownvalue.StringExact("bufnet")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("state"), knownvalue.StringExact("STATE_READY")),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("cluster_security_group").AtMapKey("arn"),
					knownvalue.StringExact(sgARN)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_CreateAndRefresh_GCP_BYOVPC creates and no-op re-applies
// the GCP BYOVPC variant with a full customer_managed_resources.gcp block.
func TestIntegration_Cluster_CreateAndRefresh_GCP_BYOVPC(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name       = "tfrp-mock-cl-a5"
		subnetName = "tfrp-subnet-a"
	)
	cfg := gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: subnetName, pscNat: "psc-nat-subnet-test", rpsql: true})

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("gcp")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("byoc")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("agent_service_account").AtMapKey("email"),
					knownvalue.StringExact("agent@tfrp-proj.iam.gserviceaccount.com")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("subnet").AtMapKey("name"),
					knownvalue.StringExact(subnetName)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("tiered_storage_bucket").AtMapKey("name"),
					knownvalue.StringExact("tfrp-tiered-bucket")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_api_service_account").AtMapKey("email"),
					knownvalue.StringExact("rpsql-api@tfrp-proj.iam.gserviceaccount.com")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_service_account").AtMapKey("email"),
					knownvalue.StringExact("rpsql@tfrp-proj.iam.gserviceaccount.com")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_cloud_storage_bucket").AtMapKey("name"),
					knownvalue.StringExact("tfrp-rpsql-storage")),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_secret_manager_prefix"),
					knownvalue.StringExact("tfrp-rpsql-")),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("state"), knownvalue.StringExact("STATE_READY")),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("subnet").AtMapKey("name"),
					knownvalue.StringExact(subnetName)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// --- Class B: In-place UpdateLeaf ---

// TestIntegration_Cluster_UpdateLeaf_Name renames the cluster in place. name is in
// the ClusterUpdate payload so the FieldMask emits "name". id stays the same
// (ValuesSame) confirming no destroy occurred.
func TestIntegration_Cluster_UpdateLeaf_Name(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		nameA = "tfrp-mock-cl-rename-a"
		nameB = "tfrp-mock-cl-rename-b"
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())
	nameChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, awsDedicatedConfig(nameA), []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(nameA)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				nameChanged.AddStateValue(clusterAddr, tfjsonpath.New("name")),
			}),
			integration.UpdateLeafStep(clusterAddr, awsDedicatedConfig(nameB), []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(nameB)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				nameChanged.AddStateValue(clusterAddr, tfjsonpath.New("name")),
			}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_ThroughputTier mutates throughput_tier in place.
func TestIntegration_Cluster_UpdateLeaf_ThroughputTier(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b2"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("throughput_tier"), knownvalue.StringExact("tier-1-aws-v3-arm")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfigWith(name, "tier-2-aws-v3-arm", "public", "us-east-1", []string{"use1-az1"}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("throughput_tier"), knownvalue.StringExact("tier-2-aws-v3-arm")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_Tags mutates the tags map. Exercises the
// cloud_provider_tags <-> tags round-trip; MapExact pins that the keys the
// control plane adds on its own never reach state while a user's key that
// shares a control-plane prefix does.
func TestIntegration_Cluster_UpdateLeaf_Tags(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b3"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `tags = { env = "dev", team = "ingest" }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{
						"env":  knownvalue.StringExact("dev"),
						"team": knownvalue.StringExact("ingest"),
					})),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `tags = { env = "prod", "cost-center" = "42", "aws-apn-identity" = "mine" }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{
						"env":              knownvalue.StringExact("prod"),
						"cost-center":      knownvalue.StringExact("42"),
						"aws-apn-identity": knownvalue.StringExact("mine"),
					})),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `tags = {}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{})),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})

	// An empty map on create has nothing to clear and reads back as an empty map.
	const emptyName = "tfrp-mock-cl-b3e"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(emptyName, `tags = {}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{})),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(emptyName, `tags = { env = "dev" }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{
						"env": knownvalue.StringExact("dev"),
					})),
				}),
		},
	})

	// A configuration that sets tags owns only its keys: a key set outside
	// Terraform never enters the plan and survives a tag edit.
	const oobName = "tfrp-mock-cl-b3o"
	envOnly := func(v string) knownvalue.Check {
		return knownvalue.MapExact(map[string]knownvalue.Check{"env": knownvalue.StringExact(v)})
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(oobName, `tags = { env = "dev" }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), envOnly("dev")),
				}),
			{
				PreConfig: func() {
					for k, v := range map[string]string{"owner": "ops", "aws-apn-identity": "mine"} {
						if !srv.Cluster.SetTagOutOfBand(oobName, k, v) {
							t.Fatalf("cluster %s not stored in the fake", oobName)
						}
					}
				},
				Config: awsDedicatedConfig(oobName, `tags = { env = "dev" }`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), envOnly("dev")),
				},
			},
			{
				Config: awsDedicatedConfig(oobName, `tags = { env = "prod" }`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(clusterAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), envOnly("prod")),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), envOnly("prod")),
				},
				Check: func(*terraform.State) error {
					got := srv.Cluster.CloudProviderTagsOf(oobName)
					if got["env"] != "prod" {
						return fmt.Errorf("update did not apply the configured key: %v", got)
					}
					for k, v := range map[string]string{"owner": "ops", "aws-apn-identity": "mine"} {
						if got[k] != v {
							return fmt.Errorf("update removed %s, a key the plan never showed: %v", k, got)
						}
					}
					return nil
				},
			},
			// tags is computed, so dropping it from the configuration keeps the
			// last applied keys; the key set outside Terraform must stay hidden
			// through an unrelated update.
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(oobName, `maintenance_window_config = { day_hour = { day_of_week = "MONDAY", hour_of_day = 3 } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), envOnly("prod")),
				}),
		},
	})

	// A tagless configuration tracks the cluster's tags as the control plane
	// holds them, so every key set outside Terraform reaches state on refresh,
	// not only the first one.
	const taglessName = "tfrp-mock-cl-b3t"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(taglessName),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.Null()),
				}),
			{
				PreConfig: func() {
					if !srv.Cluster.SetTagOutOfBand(taglessName, "owner", "ops") {
						t.Fatalf("cluster %s not stored in the fake", taglessName)
					}
				},
				Config: awsDedicatedConfig(taglessName),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{
						"owner": knownvalue.StringExact("ops"),
					})),
				},
			},
			{
				PreConfig: func() {
					if !srv.Cluster.SetTagOutOfBand(taglessName, "second", "2") {
						t.Fatalf("cluster %s not stored in the fake", taglessName)
					}
				},
				Config: awsDedicatedConfig(taglessName),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.MapExact(map[string]knownvalue.Check{
						"owner":  knownvalue.StringExact("ops"),
						"second": knownvalue.StringExact("2"),
					})),
				},
			},
		},
	})

	// The Google Cloud partner label the control plane stamps on GCP BYOC
	// clusters is a known control-plane key: a tagless configuration and the
	// datasource read it back as absent, and a configuration may not set a
	// reserved key, on create or later, because the control plane overwrites
	// it rather than rejecting it on create.
	const gcpName = "tfrp-mock-cl-b3g"
	const dsAddr = "data.redpanda_cluster.test"
	withDatasource := func(cfg string) string {
		return cfg + `
data "redpanda_cluster" "test" {
  id = redpanda_cluster.test.id
}
`
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: gcpName, tags: `tags = { "aws-apn-id" = "mine" }`}),
				ExpectError: regexp.MustCompile(`"aws-apn-id" is reserved`),
			},
			// The control plane's APN tag carries its partner account suffix, so
			// every aws-apn-id-* key is the control plane's.
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: gcpName, tags: `tags = { "aws-apn-id-123456789012" = "mine" }`}),
				ExpectError: regexp.MustCompile(`"aws-apn-id-123456789012" is reserved`),
			},
			// A redpanda- key the control plane does not reserve is still
			// stripped on read, so it must fail before apply too.
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: gcpName, tags: `tags = { "redpanda-team" = "x" }`}),
				ExpectError: regexp.MustCompile(`"redpanda-team" is reserved`),
			},
			integration.CreateStep(clusterAddr,
				withDatasource(gcpBYOVPCConfig(gcpBYOVPCOpts{name: gcpName})),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), knownvalue.Null()),
					statecheck.ExpectKnownValue(dsAddr, tfjsonpath.New("tags"), knownvalue.Null()),
				}),
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: gcpName, tags: `tags = { "goog-partner-solution" = "mine" }`}),
				ExpectError: regexp.MustCompile(`"goog-partner-solution" is reserved`),
			},
			integration.UpdateLeafStep(clusterAddr,
				withDatasource(gcpBYOVPCConfig(gcpBYOVPCOpts{name: gcpName, tags: `tags = { env = "dev" }`})),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("tags"), envOnly("dev")),
					statecheck.ExpectKnownValue(dsAddr, tfjsonpath.New("tags"), envOnly("dev")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_RedpandaNodeCount scales up node count in place.
func TestIntegration_Cluster_UpdateLeaf_RedpandaNodeCount(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b4"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_node_count = 3`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("redpanda_node_count"), knownvalue.Int32Exact(3)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_node_count = 6`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("redpanda_node_count"), knownvalue.Int32Exact(6)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_APIGatewayAccess toggles the api_gateway_access
// enum from "public" to "private".
func TestIntegration_Cluster_UpdateLeaf_APIGatewayAccess(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b5"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `api_gateway_access = "NETWORK_ACCESS_MODE_PUBLIC"`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("api_gateway_access"), knownvalue.StringExact("NETWORK_ACCESS_MODE_PUBLIC")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `api_gateway_access = "NETWORK_ACCESS_MODE_PRIVATE"`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("api_gateway_access"), knownvalue.StringExact("NETWORK_ACCESS_MODE_PRIVATE")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_ClusterConfiguration_CustomPropertiesJSON
// mutates the cluster_configuration.custom_properties_json field.
func TestIntegration_Cluster_UpdateLeaf_ClusterConfiguration_CustomPropertiesJSON(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b6"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `cluster_configuration = { custom_properties_json = "{\"auto.create.topics.enable\":\"true\"}" }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("cluster_configuration").AtMapKey("custom_properties_json"),
						knownvalue.StringExact(`{"auto.create.topics.enable":"true"}`)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_NatGateways_AdoptsChangedSampleOnUpdate pins the
// plan semantics of nat_gateways. The agent fills it from a sample of egress
// IPs taken on its own schedule, so a sample taken during an update can miss
// an IP the prior state holds: an update plans the leaf unknown and adopts
// the value read after apply, and a value changed with no update is adopted
// on refresh with an empty plan.
func TestIntegration_Cluster_NatGateways_AdoptsChangedSampleOnUpdate(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-ng"
	const (
		threeIPs = "192.0.2.10,192.0.2.11,192.0.2.12"
		twoIPs   = "192.0.2.10,192.0.2.12"
		oneIP    = "192.0.2.11"
	)

	srv.Cluster.CreateMutator = func(cl *controlplanev1.Cluster) {
		cl.NatGateways = []string{threeIPs}
	}
	srv.Cluster.UpdateMutator = func(cl *controlplanev1.Cluster) {
		cl.NatGateways = []string{twoIPs}
	}

	natGateways := tfjsonpath.New("nat_gateways")
	const updated = `cluster_configuration = { custom_properties_json = "{\"auto.create.topics.enable\":\"true\"}" }`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, natGateways,
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact(threeIPs)})),
				}),
			integration.UpdateLeafStepWithPlanChecks(clusterAddr,
				awsDedicatedConfig(name, updated),
				[]plancheck.PlanCheck{plancheck.ExpectUnknownValue(clusterAddr, natGateways)},
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, natGateways,
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact(twoIPs)})),
				}),
			{
				PreConfig: func() {
					if !srv.Cluster.SetNatGatewaysOutOfBand(name, []string{oneIP}) {
						t.Fatalf("cluster %s not stored in the fake", name)
					}
				},
				Config: awsDedicatedConfig(name, updated),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, natGateways,
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact(oneIP)})),
				},
			},
		},
	})
}

// TestIntegration_Cluster_PrivateLinkConnections_ChangeDuringUpdate covers the
// private-link endpoint lists. The control plane does not keep their order and
// endpoints connect on their own schedule, so an unrelated update can read back
// a different list: a first endpoint, another order, or a changed one. The
// update succeeds with the list known in the plan, with and without
// lifecycle.ignore_changes on the block, and the next refresh adopts the list.
func TestIntegration_Cluster_PrivateLinkConnections_ChangeDuringUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		attr   string
		block  string
		leaf   tfjsonpath.Path
		key    string
		config func(name string, extra ...string) string
		set    func(cl *controlplanev1.Cluster, ids ...string)
	}{
		{
			name: "aws",
			attr: "aws_private_link",
			block: `aws_private_link = {
  enabled            = true
  connect_console    = false
  allowed_principals = ["arn:aws:iam::123456789012:root"]
}`,
			leaf:   tfjsonpath.New("aws_private_link").AtMapKey("status").AtMapKey("vpc_endpoint_connections"),
			key:    "id",
			config: awsDedicatedConfig,
			set: func(cl *controlplanev1.Cluster, ids ...string) {
				var conns []*controlplanev1.Cluster_AWSPrivateLink_Status_VPCEndpointConnection
				for _, id := range ids {
					conns = append(conns, &controlplanev1.Cluster_AWSPrivateLink_Status_VPCEndpointConnection{Id: id})
				}
				cl.GetAwsPrivateLink().GetStatus().VpcEndpointConnections = conns
			},
		},
		{
			name: "azure",
			attr: "azure_private_link",
			block: `azure_private_link = {
  enabled               = true
  connect_console       = false
  allowed_subscriptions = ["00000000-0000-0000-0000-000000000000"]
}`,
			leaf:   tfjsonpath.New("azure_private_link").AtMapKey("status").AtMapKey("private_endpoint_connections"),
			key:    "connection_id",
			config: azureDedicatedConfig,
			set: func(cl *controlplanev1.Cluster, ids ...string) {
				var conns []*controlplanev1.Cluster_AzurePrivateLink_Status_PrivateEndpointConnection
				for _, id := range ids {
					conns = append(conns, &controlplanev1.Cluster_AzurePrivateLink_Status_PrivateEndpointConnection{ConnectionId: id})
				}
				cl.GetAzurePrivateLink().GetStatus().PrivateEndpointConnections = conns
			},
		},
		{
			name: "gcp",
			attr: "gcp_private_service_connect",
			block: `gcp_private_service_connect = {
  enabled               = true
  global_access_enabled = false
  consumer_accept_list  = [{ source = "123456789012" }]
}`,
			leaf:   tfjsonpath.New("gcp_private_service_connect").AtMapKey("status").AtMapKey("connected_endpoints"),
			key:    "endpoint",
			config: gcpDedicatedConfig,
			set: func(cl *controlplanev1.Cluster, ids ...string) {
				var conns []*controlplanev1.Cluster_GCPPrivateServiceConnect_Status_ConnectedEndpoint
				for _, id := range ids {
					conns = append(conns, &controlplanev1.Cluster_GCPPrivateServiceConnect_Status_ConnectedEndpoint{Endpoint: id})
				}
				cl.GetGcpPrivateServiceConnect().GetStatus().ConnectedEndpoints = conns
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, factories := clusterSetup(t)
			name := "tfrp-mock-cl-pl-" + tc.name

			listIs := func(ids ...string) knownvalue.Check {
				if len(ids) == 0 {
					return knownvalue.Null()
				}
				var elems []knownvalue.Check
				for _, id := range ids {
					elems = append(elems, knownvalue.ObjectPartial(map[string]knownvalue.Check{tc.key: knownvalue.StringExact(id)}))
				}
				return knownvalue.ListExact(elems)
			}
			// changeDuringUpdate updates the cluster while its list goes from
			// before to after, then re-plans the same configuration.
			changeDuringUpdate := func(cfg string, before, after []string) []resource.TestStep {
				update := integration.UpdateLeafStepWithPlanChecks(clusterAddr, cfg,
					[]plancheck.PlanCheck{plancheck.ExpectKnownValue(clusterAddr, tc.leaf, listIs(before...))}, nil)
				update.PreConfig = func() {
					srv.Cluster.UpdateMutator = func(cl *controlplanev1.Cluster) { tc.set(cl, after...) }
				}
				return []resource.TestStep{
					update,
					integration.NoopReapplyStep(clusterAddr, cfg,
						[]statecheck.StateCheck{statecheck.ExpectKnownValue(clusterAddr, tc.leaf, listIs(after...))}),
				}
			}
			tags := func(v string) string { return fmt.Sprintf("tags = { step = %q }", v) }
			ignore := fmt.Sprintf("lifecycle { ignore_changes = [%s] }", tc.attr)

			steps := []resource.TestStep{integration.CreateStep(clusterAddr, tc.config(name, tc.block), nil)}
			steps = append(steps, changeDuringUpdate(tc.config(name, tc.block, tags("connect")), nil, []string{"endpoint-a", "endpoint-b"})...)
			steps = append(steps, changeDuringUpdate(tc.config(name, tc.block, tags("reorder")), []string{"endpoint-a", "endpoint-b"}, []string{"endpoint-b", "endpoint-a"})...)
			steps = append(steps, changeDuringUpdate(tc.config(name, tc.block, tags("ignore"), ignore), []string{"endpoint-b", "endpoint-a"}, []string{"endpoint-c"})...)

			resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: steps})
		})
	}
}

// TestIntegration_Cluster_UpdateLeaf_KafkaAPI_SASL_Enabled toggles
// kafka_api.sasl.enabled from false to true.
func TestIntegration_Cluster_UpdateLeaf_KafkaAPI_SASL_Enabled(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b7"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `kafka_api = { sasl = { enabled = false } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("kafka_api").AtMapKey("sasl").AtMapKey("enabled"),
						knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `kafka_api = { sasl = { enabled = true } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("kafka_api").AtMapKey("sasl").AtMapKey("enabled"),
						knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_HTTPProxy_MTLS_Enabled toggles
// http_proxy.mtls.enabled from false to true.
func TestIntegration_Cluster_UpdateLeaf_HTTPProxy_MTLS_Enabled(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b8"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `http_proxy = { mtls = { enabled = false } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("http_proxy").AtMapKey("mtls").AtMapKey("enabled"),
						knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `http_proxy = { mtls = { enabled = true } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("http_proxy").AtMapKey("mtls").AtMapKey("enabled"),
						knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_LegacyMTLS_BlockRemovalRejected pins that dropping a
// service's mtls block while mTLS is enabled is rejected at plan time, and that
// an explicit enabled = false remains the way to disable it.
func TestIntegration_Cluster_LegacyMTLS_BlockRemovalRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-mtls-rm"
	enabled := tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled")
	withMTLS := `kafka_api = { mtls = { enabled = true, ca_certificates_pem = ["` + testCAPem + `"] } }`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, awsDedicatedConfig(name, withMTLS),
				[]statecheck.StateCheck{statecheck.ExpectKnownValue(clusterAddr, enabled, knownvalue.Bool(true))}),
			{
				Config:      awsDedicatedConfig(name),
				ExpectError: regexp.MustCompile(`(?s)Ambiguous mTLS Removal.*kafka_api\.mtls\.enabled\s*=\s*false`),
			},
			integration.UpdateLeafStep(clusterAddr, awsDedicatedConfig(name, `kafka_api = { mtls = { enabled = false } }`),
				[]statecheck.StateCheck{statecheck.ExpectKnownValue(clusterAddr, enabled, knownvalue.Bool(false))}),
			integration.NoopReapplyStep(clusterAddr, awsDedicatedConfig(name), nil),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_KafkaConnect_Enabled proves that
// GenerateProtobufDiffAndUpdateMask correctly detects the presence change when
// the user adds a kafka_connect block (null → { enabled = false }). The
// const=false constraint on KafkaConnect.enabled means enabled=true is invalid;
// only the null→false transition is testable. With the proto3 zero-value
// presence fix the mask includes kafka_connect, the fake stores it, and the
// post-apply Read returns the block in state.
func TestIntegration_Cluster_UpdateLeaf_KafkaConnect_Enabled(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-kc"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_connect"), knownvalue.Null()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `kafka_connect = { enabled = false }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("kafka_connect").AtMapKey("enabled"),
						knownvalue.Bool(false)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_Rpsql exercises the rpsql block in place:
// enable (null→enabled), enable-after-disable (re-derives the computed url),
// a replicas scale, and a zones set, all as ResourceActionUpdate. The scale
// and zones steps prove clustermask.ExpandLeafPaths round-trips the granular
// mask paths (rpsql.enabled / rpsql.replicas / rpsql.zones).
func TestIntegration_Cluster_UpdateLeaf_Rpsql(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-rpsql"
	const mockURL = "https://mock.rpsql.redpanda.cloud"
	const mockRpsqlVersion = "mock-rpsql-v1"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("replicas"), knownvalue.Int32Exact(0)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("url"), knownvalue.StringExact("")),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Enable in place: url is re-derived to the provisioned endpoint and
			// the control plane assigns the first cluster zone. A plain
			// UseStateForUnknown would hold zones at the prior null and the
			// server-assigned zone would trip inconsistent-result; the
			// rise-aware pin exists for this edge.
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `rpsql = { enabled = true }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("url"), knownvalue.StringExact(mockURL)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("version"), knownvalue.StringExact(mockRpsqlVersion)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az1")})),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Scale replicas in place. The PreApply check pins the steady-state
			// zone pin: zones stay known inside an unrelated update plan instead
			// of churning to "known after apply".
			integration.UpdateLeafStepWithPlanChecks(clusterAddr,
				awsDedicatedConfig(name, `rpsql = { enabled = true, replicas = 3 }`),
				[]plancheck.PlanCheck{
					plancheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az1")})),
				},
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("replicas"), knownvalue.Int32Exact(3)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("url"), knownvalue.StringExact(mockURL)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Writing the auto-assigned zone into config is convergence, not a
			// change: the plan is a no-op.
			integration.NoopReapplyStep(clusterAddr,
				awsDedicatedConfig(name, `rpsql = { enabled = true, replicas = 3, zones = ["use1-az1"] }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az1")})),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Changing the zone is rejected by the control plane: on this
			// single-zone cluster the membership check fires first (the exact
			// rejection live validation observed); state survives the failure.
			{
				Config:      awsDedicatedConfig(name, `rpsql = { enabled = true, replicas = 3, zones = ["use1-az2"] }`),
				ExpectError: regexp.MustCompile("is not one of the cluster zones"),
			},
			// Disable clears zones: the control plane replaces the whole spec
			// with a bare disabled one, so zones read back empty alongside the
			// cleared url and reset replicas. Pinning the prior zones across
			// this fall would promise a value the post-apply read contradicts
			// with null.
			// (replicas is omitted here: the control plane resets it to 0 on
			// disable, so a config replicas>0 would fight the server value.)
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `rpsql = { enabled = false }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("replicas"), knownvalue.Int32Exact(0)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("zones"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("url"), knownvalue.StringExact("")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("version"), knownvalue.StringExact("")),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Explicit zones alongside enabled=false are rejected at plan time:
			// the control plane would clear them, and Terraform requires
			// plan==config for a known Optional value, so no plan modifier can
			// reconcile the pair; only a config validator can.
			{
				Config:      awsDedicatedConfig(name, `rpsql = { enabled = false, zones = ["use1-az1"] }`),
				ExpectError: regexp.MustCompile(`cannot\s+be\s+set\s+while`),
			},
			// Same for a non-zero replicas; an explicit 0 stays legal because it
			// matches the server's cleared value.
			{
				Config:      awsDedicatedConfig(name, `rpsql = { enabled = false, replicas = 3 }`),
				ExpectError: regexp.MustCompile(`cannot\s+be\s+set\s+while`),
			},
			// Re-enable after a disable: the server cleared zones, so this is a
			// fresh enable again and the defaulter re-assigns the first cluster
			// zone.
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `rpsql = { enabled = true, replicas = 3 }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az1")})),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Datasource read of the same cluster surfaces the rpsql block.
			integration.NoopReapplyStep(clusterAddr,
				awsDedicatedConfig(name, `rpsql = { enabled = true, replicas = 3, zones = ["use1-az1"] }`)+`
data "redpanda_cluster" "test" {
  id = redpanda_cluster.test.id
}
`,
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", tfjsonpath.New("rpsql").AtMapKey("replicas"), knownvalue.Int32Exact(3)),
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", tfjsonpath.New("rpsql").AtMapKey("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az1")})),
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", tfjsonpath.New("rpsql").AtMapKey("url"), knownvalue.StringExact(mockURL)),
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", tfjsonpath.New("rpsql").AtMapKey("version"), knownvalue.StringExact(mockRpsqlVersion)),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_MaintenanceWindow_DayHour sets
// maintenance_window_config.day_hour from unset to {MONDAY,3} then mutates to
// {FRIDAY,17}. Validates the day_hour oneof variant and the v10d band-aid
// UseStateForUnknown on the unspecified field.
func TestIntegration_Cluster_UpdateLeaf_MaintenanceWindow_DayHour(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b10"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `maintenance_window_config = { day_hour = { day_of_week = "MONDAY", hour_of_day = 3 } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("day_of_week"),
						knownvalue.StringExact("MONDAY")),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("hour_of_day"),
						knownvalue.Int32Exact(3)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `maintenance_window_config = { day_hour = { day_of_week = "FRIDAY", hour_of_day = 17 } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("day_of_week"),
						knownvalue.StringExact("FRIDAY")),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("hour_of_day"),
						knownvalue.Int32Exact(17)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `maintenance_window_config = { day_hour = { day_of_week = "FRIDAY", hour_of_day = 0 } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("hour_of_day"),
						knownvalue.Int32Exact(0)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_MaintenanceWindow_Anytime flips
// maintenance_window_config from day_hour to anytime=true, exercising the
// oneof variant flip. The v10d band-aid USFU on unspecified keeps it null
// rather than churning.
func TestIntegration_Cluster_UpdateLeaf_MaintenanceWindow_Anytime(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b11"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `maintenance_window_config = { day_hour = { day_of_week = "MONDAY", hour_of_day = 3 } }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("day_of_week"),
						knownvalue.StringExact("MONDAY")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `maintenance_window_config = { anytime = true }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("maintenance_window_config").AtMapKey("anytime"),
						knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_AWSPrivateLink_Enabled toggles
// aws_private_link.enabled and exercises Cluster.ModifyPlan's endpoint-Unknown
// marking.
func TestIntegration_Cluster_UpdateLeaf_AWSPrivateLink_Enabled(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b13"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `aws_private_link = {
  enabled            = false
  connect_console    = false
  allowed_principals = ["arn:aws:iam::123456789012:root"]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `aws_private_link = {
  enabled            = true
  connect_console    = false
  allowed_principals = ["arn:aws:iam::123456789012:root"]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Disable in place: the control plane drops the whole block, so the
			// computed children (status, supported_regions) must plan known-null
			// rather than unknown, or else "must be known after apply". Guards the
			// status plan modifier / ModifyPlan reconciliation on the disable path.
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `aws_private_link = {
  enabled            = false
  connect_console    = false
  allowed_principals = ["arn:aws:iam::123456789012:root"]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("aws_private_link").AtMapKey("status"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_AzurePrivateLink_Enabled toggles
// azure_private_link.enabled in place. Regression guard for the fake's
// azure_private_link update path: azure_private_link's ClusterUpdate wire type
// differs from the read shape, so the mask must be applied by an explicit case
// rather than the panic-prone default reflection branch.
func TestIntegration_Cluster_UpdateLeaf_AzurePrivateLink_Enabled(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b13a"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				azureDedicatedConfig(name, `azure_private_link = {
  enabled               = false
  connect_console       = false
  allowed_subscriptions = ["00000000-0000-0000-0000-000000000000"]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("azure_private_link").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				azureDedicatedConfig(name, `azure_private_link = {
  enabled               = true
  connect_console       = false
  allowed_subscriptions = ["00000000-0000-0000-0000-000000000000"]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("azure_private_link").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_AWSPrivateLink_SupportedRegions pins supported_regions
// as Optional+Computed with UseStateForUnknown when unset. A proto3 repeated
// field cannot distinguish empty from absent, so the server's "[]" flattens to
// null; a plain Optional leaf or UseNonNullStateForUnknown would churn every plan.
func TestIntegration_Cluster_AWSPrivateLink_SupportedRegions(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-344"
	plBlock := func(extra string) string {
		return `aws_private_link = {
  enabled            = true
  connect_console    = false
  allowed_principals = ["arn:aws:iam::123456789012:root"]
` + extra + `}`
	}
	plBody := func(extra string) string {
		return awsDedicatedConfig(name, plBlock(extra))
	}
	cfg := plBody("")
	srPath := tfjsonpath.New("aws_private_link").AtMapKey("supported_regions")
	statusPath := tfjsonpath.New("aws_private_link").AtMapKey("status")
	connsPath := statusPath.AtMapKey("vpc_endpoint_connections")

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						// computed_only => known after apply (null pre-fix).
						plancheck.ExpectUnknownValue(clusterAddr, srPath),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, srPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(true)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				},
			},
			// Re-plan: UseStateForUnknown holds the null value, no churn.
			integration.NoopReapplyStep(clusterAddr, cfg, nil),
			// Unrelated update while lifecycle.ignore_changes covers the block:
			// Terraform hands the provider a config whose status is copied from
			// state, so the status children are plan-modified one by one instead
			// of the object as a whole. The control plane sends an empty
			// connection list as absent, so the leaf is null in state and must
			// still plan known-null rather than "known after apply".
			integration.UpdateLeafStepWithPlanChecks(clusterAddr,
				awsDedicatedConfig(name, plBlock(""),
					`tags = { env = "ignore-changes" }`,
					`lifecycle { ignore_changes = [aws_private_link] }`),
				[]plancheck.PlanCheck{
					plancheck.ExpectKnownValue(clusterAddr, statusPath, knownvalue.NotNull()),
					plancheck.ExpectKnownValue(clusterAddr, connsPath, knownvalue.Null()),
				},
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connsPath, knownvalue.Null()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// null -> set: in-place update applies the user value.
			integration.UpdateLeafStep(clusterAddr,
				plBody(`  supported_regions  = ["us-east-1"]
`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, srPath, knownvalue.ListExact([]knownvalue.Check{
						knownvalue.StringExact("us-east-1"),
					})),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// set -> changed: in-place update replaces the list.
			integration.UpdateLeafStep(clusterAddr,
				plBody(`  supported_regions  = ["us-east-1", "us-west-2"]
`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, srPath, knownvalue.ListExact([]knownvalue.Check{
						knownvalue.StringExact("us-east-1"),
						knownvalue.StringExact("us-west-2"),
					})),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Omitted attribute: Optional+Computed+UseStateForUnknown keeps the
			// last applied value, no churn.
			integration.NoopReapplyStep(clusterAddr, cfg,
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, srPath, knownvalue.ListExact([]knownvalue.Check{
						knownvalue.StringExact("us-east-1"),
						knownvalue.StringExact("us-west-2"),
					})),
				}),
			// Explicit []: the wire erases empty-vs-absent; the prev-aware list
			// flatten carries the planned [] through read-back.
			integration.UpdateLeafStep(clusterAddr,
				plBody(`  supported_regions  = []
`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, srPath, knownvalue.ListSizeExact(0)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_GCPPrivateServiceConnect_Toggle toggles
// gcp_private_service_connect.enabled from false to true.
func TestIntegration_Cluster_UpdateLeaf_GCPPrivateServiceConnect_Toggle(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b14"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				gcpDedicatedConfig(name, `gcp_private_service_connect = {
  enabled              = false
  global_access_enabled = false
  consumer_accept_list = [{ source = "my-gcp-project-id" }]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_private_service_connect").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpDedicatedConfig(name, `gcp_private_service_connect = {
  enabled              = true
  global_access_enabled = false
  consumer_accept_list = [{ source = "my-gcp-project-id" }]
}`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_private_service_connect").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_GCPGlobalAccessAPIGateway toggles the
// write-only intent input gcp_enable_global_access_api_gateway false->true->false
// and asserts the separate computed status gcp_global_access_api_gateway_enabled
// reflects it each way (the flip-back exercises the true->false diff-mask path).
func TestIntegration_Cluster_UpdateLeaf_GCPGlobalAccessAPIGateway(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b16"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				gcpDedicatedConfig(name, `gcp_enable_global_access_api_gateway = false`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_enable_global_access_api_gateway"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_global_access_api_gateway_enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpDedicatedConfig(name, `gcp_enable_global_access_api_gateway = true`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_enable_global_access_api_gateway"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_global_access_api_gateway_enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpDedicatedConfig(name, `gcp_enable_global_access_api_gateway = false`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_enable_global_access_api_gateway"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("gcp_global_access_api_gateway_enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_ReadReplicaClusterIds mutates
// read_replica_cluster_ids from empty to a two-element list.
func TestIntegration_Cluster_UpdateLeaf_ReadReplicaClusterIds(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-b15"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `read_replica_cluster_ids = ["00000000000000000001", "00000000000000000002"]`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("read_replica_cluster_ids"),
						knownvalue.ListExact([]knownvalue.Check{
							knownvalue.StringExact("00000000000000000001"),
							knownvalue.StringExact("00000000000000000002"),
						})),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// --- Class C: RequiresReplace ---

// TestIntegration_Cluster_RequiresReplace_CloudProvider mutates cloud_provider from
// "aws" to "gcp". Both region and zones must be consistent with the new
// provider. idChanged proves destroy-before-create occurred.
func TestIntegration_Cluster_RequiresReplace_CloudProvider(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c1"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("aws")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				gcpDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cloud_provider"), knownvalue.StringExact("gcp")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_ConnectionType mutates connection_type from
// "public" to "private". idChanged proves destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_ConnectionType(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c2"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				awsDedicatedConfigWith(name, "tier-1-aws-v3-arm", "private", "us-east-1", []string{"use1-az1"}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_NetworkID switches the cluster's network_id
// between two declared networks. idChanged proves destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_NetworkID(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c3"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				twoNetConfig(name, "net1"),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				twoNetConfig(name, "net2"),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_Region mutates region from "us-east-1" to
// "us-west-2". idChanged proves destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_Region(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c4"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("region"), knownvalue.StringExact("us-east-1")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				awsDedicatedConfigWith(name, "tier-1-aws-v3-arm", "public", "us-west-2", []string{"usw2-az1"}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("region"), knownvalue.StringExact("us-west-2")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_ResourceGroupID switches the cluster's
// resource_group_id between two declared resource groups. idChanged proves
// destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_ResourceGroupID(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c5"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				twoRGConfig(name, "rg1"),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				twoRGConfig(name, "rg2"),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_Zones mutates zones from ["use1-az1"] to
// ["use1-az2"]. idChanged proves destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_Zones(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c6"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az1")})),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				awsDedicatedConfigWith(name, "tier-1-aws-v3-arm", "public", "us-east-1", []string{"use1-az2"}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("zones"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("use1-az2")})),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_ClusterType flips cluster_type from
// "dedicated" to "byoc". Also switches connection_type to "private" (best
// practice for BYOC). idChanged proves destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_ClusterType(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c7"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("dedicated")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				awsDedicatedConfigBYOC(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("cluster_type"), knownvalue.StringExact("byoc")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_RequiresReplace_RedpandaVersion explicitly sets
// redpanda_version (Optional+RR extra field) and then mutates it.
// idChanged proves destroy-before-create.
func TestIntegration_Cluster_RequiresReplace_RedpandaVersion(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-c8"

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_version = "24.3"`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.RequiresReplaceStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_version = "25.1"`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_AWS exercises the full customer_managed_resources.aws
// update contract against the cloudv2-faithful fake:
//  1. enable Redpanda SQL and supply the rpsql CMR leaves in one apply (empty->value)
//     as an in-place update, not a destroy (the fix in cloudv2 74f27f5efe);
//  2. changing an already-set rpsql leaf while rpsql is enabled is rejected as
//     immutable (validateRPSqlCMRImmutability);
//  3. the non-rpsql redpanda_connect_security_group updates freely in place;
//  4. the immutable cluster_security_group still forces destroy-before-create.
func TestIntegration_Cluster_CMR_AWS(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name     = "tfrp-mock-cl-c9"
		sgA      = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-cluster-a"
		sgB      = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-cluster-b"
		connectA = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-connect-a"
		connectB = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-connect-b"
		rpsqlSGA = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rpsql-a"
		rpsqlSGB = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rpsql-b"
	)
	clusterSGPath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("cluster_security_group").AtMapKey("arn")
	connectPath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("redpanda_connect_security_group").AtMapKey("arn")
	rpsqlSGPath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("rpsql_security_group").AtMapKey("arn")

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())
	idSame := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			// 1. Create without Redpanda SQL. rpsql CMR absent; redpanda_connect set.
			integration.CreateStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, clusterSGARN: sgA, connectSGARN: connectA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, clusterSGPath, knownvalue.StringExact(sgA)),
					statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.StringExact(connectA)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("replicas"), knownvalue.Int32Exact(0)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// 2a. Enabling rpsql WITHOUT the rpsql CMR leaves is rejected
			// (cloudv2 validateRPSqlCMRFields on the merged BYOVPC spec).
			{
				Config: awsBYOVPCConfig(awsBYOVPCOpts{
					name: name, clusterSGARN: sgA, connectSGARN: connectA,
					rpsql: true, omitRpsqlCMR: true,
				}),
				ExpectError: regexp.MustCompile("rpsql_node_group_instance_profile is required"),
			},
			// 2. Enable rpsql AND supply the rpsql CMR leaves in one apply: in-place.
			integration.UpdateLeafStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, clusterSGARN: sgA, connectSGARN: connectA, rpsql: true, rpsqlSGARN: rpsqlSGA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, rpsqlSGPath, knownvalue.StringExact(rpsqlSGA)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// 3. Changing an already-set rpsql leaf while enabled is rejected.
			{
				Config: awsBYOVPCConfig(awsBYOVPCOpts{name: name, clusterSGARN: sgA, connectSGARN: connectA, rpsql: true, rpsqlSGARN: rpsqlSGB}),
				// Substring kept short so the framework's ~76-col detail wrapping
				// cannot split it (the full message ends "...Redpanda SQL is enabled").
				ExpectError: regexp.MustCompile("rpsql_security_group is immutable"),
			},
			// 4. Non-rpsql redpanda_connect leaf updates freely in place.
			integration.UpdateLeafStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, clusterSGARN: sgA, connectSGARN: connectB, rpsql: true, rpsqlSGARN: rpsqlSGA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.StringExact(connectB)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// 5. Immutable cluster_security_group: destroy-before-create.
			integration.RequiresReplaceStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, clusterSGARN: sgB, connectSGARN: connectB, rpsql: true, rpsqlSGARN: rpsqlSGA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, clusterSGPath, knownvalue.StringExact(sgB)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_GCP exercises the full customer_managed_resources.gcp
// update contract against the cloudv2-faithful fake, mirroring the AWS case:
//  1. enable Redpanda SQL and supply the rpsql CMR leaves in one apply (empty->value)
//     as an in-place update, not a destroy;
//  2. changing an already-set rpsql leaf while rpsql is enabled is rejected as
//     immutable;
//  3. the non-rpsql psc_nat_subnet_name updates freely in place;
//  4. the immutable subnet.name still forces destroy-before-create.
func TestIntegration_Cluster_CMR_GCP(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name        = "tfrp-mock-cl-c10"
		subnetNameA = "tfrp-subnet-a"
		subnetNameB = "tfrp-subnet-b"
		saA         = "rpsql-a@tfrp-proj.iam.gserviceaccount.com"
		saB         = "rpsql-b@tfrp-proj.iam.gserviceaccount.com"
	)
	subnetPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("subnet").AtMapKey("name")
	pscPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("psc_nat_subnet_name")
	rpsqlSAPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_service_account").AtMapKey("email")

	idChanged := statecheck.CompareValue(compare.ValuesDiffer())
	idSame := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			// 1. Create without Redpanda SQL. rpsql CMR absent; psc_nat set.
			integration.CreateStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: subnetNameA, pscNat: "psc-nat-a"}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, subnetPath, knownvalue.StringExact(subnetNameA)),
					statecheck.ExpectKnownValue(clusterAddr, pscPath, knownvalue.StringExact("psc-nat-a")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("replicas"), knownvalue.Int32Exact(0)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// 2. Enable rpsql AND supply the rpsql CMR leaves in one apply: in-place.
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: subnetNameA, pscNat: "psc-nat-a", rpsql: true, rpsqlSAEmail: saA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(clusterAddr, rpsqlSAPath, knownvalue.StringExact(saA)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// 3. Changing an already-set rpsql leaf while enabled is rejected.
			{
				Config: gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: subnetNameA, pscNat: "psc-nat-a", rpsql: true, rpsqlSAEmail: saB}),
				// Substring kept short so the framework's ~76-col detail wrapping
				// cannot split it (the full message ends "...Redpanda SQL is enabled").
				ExpectError: regexp.MustCompile("rpsql_service_account is immutable"),
			},
			// 4. Non-rpsql psc_nat_subnet_name updates freely in place.
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: subnetNameA, pscNat: "psc-nat-b", rpsql: true, rpsqlSAEmail: saA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, pscPath, knownvalue.StringExact("psc-nat-b")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// 5. Immutable subnet.name: destroy-before-create.
			integration.RequiresReplaceStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: subnetNameB, pscNat: "psc-nat-b", rpsql: true, rpsqlSAEmail: saA}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, subnetPath, knownvalue.StringExact(subnetNameB)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idChanged.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_GCP_ConnectServiceAccounts pins the Redpanda
// Connect, Connect API and Operator service accounts as in-place updatable: a
// cluster created without them can add and change them without a replace, which
// is what an existing Terraform-created BYOVPC cluster needs to turn on Redpanda
// Connect. Leaving them out again clears them, which is how a configuration
// turns Connect off.
func TestIntegration_Cluster_CMR_GCP_ConnectServiceAccounts(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name       = "tfrp-mock-cl-rpcn-sa"
		connectA   = "rpcn-a@tfrp-proj.iam.gserviceaccount.com"
		connectB   = "rpcn-b@tfrp-proj.iam.gserviceaccount.com"
		connectAPI = "rpcn-api@tfrp-proj.iam.gserviceaccount.com"
		operator   = "rp-op@tfrp-proj.iam.gserviceaccount.com"
	)
	gcpPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp")
	connectPath := gcpPath.AtMapKey("redpanda_connect_service_account")
	connectAPIPath := gcpPath.AtMapKey("redpanda_connect_api_service_account")
	operatorPath := gcpPath.AtMapKey("redpanda_operator_service_account")

	withSAs := func(connect string) gcpBYOVPCOpts {
		return gcpBYOVPCOpts{name: name, connectSAEmail: connect, connectAPISAEmail: connectAPI, operatorSAEmail: operator}
	}
	idSame := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, connectAPIPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, operatorPath, knownvalue.Null()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(withSAs(connectA)),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath.AtMapKey("email"), knownvalue.StringExact(connectA)),
					statecheck.ExpectKnownValue(clusterAddr, connectAPIPath.AtMapKey("email"), knownvalue.StringExact(connectAPI)),
					statecheck.ExpectKnownValue(clusterAddr, operatorPath.AtMapKey("email"), knownvalue.StringExact(operator)),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.ImportRoundTripStep(clusterAddr, nil, []string{"allow_deletion"}),
			integration.NoopReapplyStep(clusterAddr,
				gcpBYOVPCConfig(withSAs(connectA))+`
data "redpanda_cluster" "test" {
  id = redpanda_cluster.test.id
}
`,
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", connectPath.AtMapKey("email"), knownvalue.StringExact(connectA)),
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", connectAPIPath.AtMapKey("email"), knownvalue.StringExact(connectAPI)),
					statecheck.ExpectKnownValue("data.redpanda_cluster.test", operatorPath.AtMapKey("email"), knownvalue.StringExact(operator)),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(withSAs(connectB)),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath.AtMapKey("email"), knownvalue.StringExact(connectB)),
					statecheck.ExpectKnownValue(clusterAddr, operatorPath.AtMapKey("email"), knownvalue.StringExact(operator)),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, connectAPIPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, operatorPath, knownvalue.Null()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_GCP_ConnectServiceAccountsPaired pins the two
// Redpanda Connect accounts as both-or-neither at plan: the control plane turns
// Connect on only when both are set, so one alone would apply cleanly and leave
// Connect off without a word.
func TestIntegration_Cluster_CMR_GCP_ConnectServiceAccountsPaired(t *testing.T) {
	_, factories := clusterSetup(t)
	connectUnpaired := regexp.MustCompile("Redpanda Connect needs both")

	const name = "tfrp-mock-cl-rpcn-pair"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, connectSAEmail: "rpcn@tfrp-proj.iam.gserviceaccount.com"}),
				PlanOnly:    true,
				ExpectError: connectUnpaired,
			},
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, connectAPISAEmail: "rpcn-api@tfrp-proj.iam.gserviceaccount.com"}),
				PlanOnly:    true,
				ExpectError: connectUnpaired,
			},
			// The operator account stands alone.
			integration.CreateStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, operatorSAEmail: "rp-op@tfrp-proj.iam.gserviceaccount.com"}),
				nil),
			{
				Config: gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, operatorSAEmail: "rp-op@tfrp-proj.iam.gserviceaccount.com",
					connectSAEmail: "rpcn@tfrp-proj.iam.gserviceaccount.com"}),
				PlanOnly:    true,
				ExpectError: connectUnpaired,
			},
		},
	})
}

// TestIntegration_Cluster_CMR_GCP_ConnectAccountRemovedAloneRefused pins that
// leaving one Connect account out of a config while the cluster holds it is
// refused at plan: applying would clear it and strand the other with Connect
// off. Rotating one account while keeping the other is an in-place update,
// and leaving both out clears both.
func TestIntegration_Cluster_CMR_GCP_ConnectAccountRemovedAloneRefused(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name       = "tfrp-mock-cl-rpcn-one"
		connectA   = "rpcn-a@tfrp-proj.iam.gserviceaccount.com"
		connectB   = "rpcn-b@tfrp-proj.iam.gserviceaccount.com"
		connectAPI = "rpcn-api@tfrp-proj.iam.gserviceaccount.com"
	)
	gcpPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp")
	connectEmail := gcpPath.AtMapKey("redpanda_connect_service_account").AtMapKey("email")
	apiEmail := gcpPath.AtMapKey("redpanda_connect_api_service_account").AtMapKey("email")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, connectSAEmail: connectA, connectAPISAEmail: connectAPI}), nil),
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, connectSAEmail: connectA}),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Remove\s+both\s+accounts`),
			},
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, connectSAEmail: connectB, connectAPISAEmail: connectAPI}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectEmail, knownvalue.StringExact(connectB)),
					statecheck.ExpectKnownValue(clusterAddr, apiEmail, knownvalue.StringExact(connectAPI)),
				}),
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_service_account"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_api_service_account"), knownvalue.Null()),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_AWS_ConnectPairRequired pins the AWS Connect
// instance profile and security group as both-or-neither at plan: the control
// plane provisions Connect only when both are set, so one alone would apply
// cleanly and leave Connect off.
func TestIntegration_Cluster_CMR_AWS_ConnectPairRequired(t *testing.T) {
	_, factories := clusterSetup(t)
	connectUnpaired := regexp.MustCompile("Redpanda Connect needs both")

	const name = "tfrp-mock-cl-rpcn-aws-pair"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:      awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectProfile: true}),
				PlanOnly:    true,
				ExpectError: connectUnpaired,
			},
			{
				Config:      awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectSG: true}),
				PlanOnly:    true,
				ExpectError: connectUnpaired,
			},
			integration.CreateStep(clusterAddr, awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectSG: true, omitConnectProfile: true}), nil),
			{
				Config:      awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectProfile: true}),
				PlanOnly:    true,
				ExpectError: connectUnpaired,
			},
		},
	})
}

// TestIntegration_Cluster_CMR_RpsqlLeavesNeedEnabledRpsql pins the rpsql_* CMR
// leaves as rejected at plan whenever the planned Redpanda SQL state is off,
// including a config that leaves the rpsql block out: on create that means the
// server default (off), and on a disabled cluster it means the state value.
// The control plane clears the leaves in both cases, so they could never read
// back.
func TestIntegration_Cluster_CMR_RpsqlLeavesNeedEnabledRpsql(t *testing.T) {
	createdOff := regexp.MustCompile(`is\s+created\s+with\s+Redpanda\s+SQL\s+off`)
	keepsOff := regexp.MustCompile(`keeps\s+its\s+current\s+setting`)
	t.Run("gcp create", func(t *testing.T) {
		_, factories := clusterSetup(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: "tfrp-mock-cl-rpsql-c", rpsql: true, omitRpsqlBlock: true}),
				PlanOnly:    true,
				ExpectError: createdOff,
			}},
		})
	})
	t.Run("aws create", func(t *testing.T) {
		_, factories := clusterSetup(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{{
				Config:      awsBYOVPCConfig(awsBYOVPCOpts{name: "tfrp-mock-cl-rpsql-c", rpsql: true, omitRpsqlBlock: true}),
				PlanOnly:    true,
				ExpectError: createdOff,
			}},
		})
	})
	t.Run("gcp update of a disabled cluster", func(t *testing.T) {
		_, factories := clusterSetup(t)
		const name = "tfrp-mock-cl-rpsql-u"
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				integration.CreateStep(clusterAddr, gcpBYOVPCConfig(gcpBYOVPCOpts{name: name}), nil),
				{
					Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, omitRpsqlBlock: true}),
					PlanOnly:    true,
					ExpectError: keepsOff,
				},
			},
		})
	})
}

// TestIntegration_Cluster_CMR_RpsqlBlockUnknownAtCreate pins that a create
// whose rpsql block is not known at plan defers the rpsql_* check: once known
// it may well be enabled.
func TestIntegration_Cluster_CMR_RpsqlBlockUnknownAtCreate(t *testing.T) {
	_, factories := clusterSetup(t)

	cfg := gcpBYOVPCConfig(gcpBYOVPCOpts{name: "tfrp-mock-cl-rpsql-unk", rpsql: true})
	unknown := strings.Replace(cfg, "rpsql             = { enabled = true }", "rpsql             = terraform_data.sql.output", 1) + `
resource "terraform_data" "sql" {
  input = { enabled = true }
}
`
	if unknown == cfg {
		t.Fatal("rpsql block not found in config")
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: unknown,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
			},
		}},
	})
}

// TestIntegration_Cluster_CMR_ConnectPairUnchangedLoneBlockPlans pins that a
// lone Connect block the cluster already holds does not fail every plan: a
// lone half the control plane holds never turned Connect on, so the config
// may keep it unchanged with a warning, and only adding or changing a half is
// an error. A lone half the config never names is cleared like any other
// value the configuration leaves out.
func TestIntegration_Cluster_CMR_ConnectPairUnchangedLoneBlockPlans(t *testing.T) {
	t.Run("aws block named in config", func(t *testing.T) {
		srv, factories := clusterSetup(t)
		const (
			name      = "tfrp-mock-cl-rpcn-lone"
			connectSG = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-connect-lone"
		)
		var id string
		create := integration.CreateStep(clusterAddr, awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectSG: true, omitConnectProfile: true}), nil)
		create.Check = captureClusterID(&id)
		lone := integration.NoopReapplyStep(clusterAddr, awsBYOVPCConfig(awsBYOVPCOpts{name: name, connectSGARN: connectSG, omitConnectProfile: true}), nil)
		lone.PreConfig = updateCMROutOfBand(t, srv, &id, &controlplanev1.CustomerManagedResourcesUpdate{
			CloudProvider: &controlplanev1.CustomerManagedResourcesUpdate_Aws{Aws: &controlplanev1.CustomerManagedResourcesUpdate_AWS{
				RedpandaConnectSecurityGroup: &controlplanev1.AWSSecurityGroup{Arn: connectSG},
			}},
		}, "customer_managed_resources.aws.redpanda_connect_security_group")
		resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{create, lone}})
	})

	t.Run("gcp account set only on the server", func(t *testing.T) {
		srv, factories := clusterSetup(t)
		cfg := gcpBYOVPCConfig(gcpBYOVPCOpts{name: "tfrp-mock-cl-rpcn-half"})
		var id string
		create := integration.CreateStep(clusterAddr, cfg, nil)
		create.Check = captureClusterID(&id)
		cleared := integration.UpdateLeafStep(clusterAddr, cfg, []statecheck.StateCheck{
			statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("redpanda_connect_service_account"), knownvalue.Null()),
		})
		cleared.PreConfig = updateCMROutOfBand(t, srv, &id, &controlplanev1.CustomerManagedResourcesUpdate{
			CloudProvider: &controlplanev1.CustomerManagedResourcesUpdate_Gcp{Gcp: &controlplanev1.CustomerManagedResourcesUpdate_GCP{
				RedpandaConnectServiceAccount: &controlplanev1.GCPServiceAccount{Email: "rpcn@tfrp-proj.iam.gserviceaccount.com"},
			}},
		}, "customer_managed_resources.gcp.redpanda_connect_service_account")
		resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{create, cleared}})
	})
}

// TestIntegration_Cluster_CMR_MoveToPlainNetwork pins the one replace that may
// drop customer_managed_resources: moving the cluster to a network without
// them. The control plane refuses customer-managed resources on such a
// network, so the block has to go in the same apply.
func TestIntegration_Cluster_CMR_MoveToPlainNetwork(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-cmr-move"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, withPlainNetwork: true,
				connectSAEmail: "rpcn@tfrp-proj.iam.gserviceaccount.com", connectAPISAEmail: "rpcn-api@tfrp-proj.iam.gserviceaccount.com",
				operatorSAEmail: "rp-op@tfrp-proj.iam.gserviceaccount.com"}), nil),
			integration.RequiresReplaceStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, onPlainNetwork: true, omitCMR: true}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("customer_managed_resources"), knownvalue.Null()),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_MoveToOtherCMRNetworkNeedsBlock pins that only a
// network without customer-managed resources lets the block go: a cluster on
// one that has them needs them too, and the control plane would refuse the
// create only after the old cluster had been destroyed.
func TestIntegration_Cluster_CMR_MoveToOtherCMRNetworkNeedsBlock(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-cmr-move-cmr"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, withOtherCMRNetwork: true}), nil),
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, onOtherCMRNetwork: true, omitCMR: true}),
				ExpectError: regexp.MustCompile(`has\s+customer-managed\s+resources`),
			},
		},
	})
}

// TestIntegration_Cluster_CMR_ReplaceWithStateOnlyRpsql pins that a replace is
// refused while an enabled rpsql block lives only in state: the block is
// Optional+Computed, so a config without it keeps Redpanda SQL on in place,
// but a replace plans the new cluster from config alone and would come up
// with it off. Connect accounts never live only in state: a config without
// them clears them in place, and a config with them carries them over.
func TestIntegration_Cluster_CMR_ReplaceWithStateOnlyRpsql(t *testing.T) {
	const (
		connect    = "rpcn@tfrp-proj.iam.gserviceaccount.com"
		connectAPI = "rpcn-api@tfrp-proj.iam.gserviceaccount.com"
		operator   = "rp-op@tfrp-proj.iam.gserviceaccount.com"
	)
	gcpPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp")
	withSAs := func(name, subnet string) gcpBYOVPCOpts {
		return gcpBYOVPCOpts{name: name, subnetName: subnet, connectSAEmail: connect, connectAPISAEmail: connectAPI, operatorSAEmail: operator}
	}

	t.Run("rpsql block dropped from config", func(t *testing.T) {
		_, factories := clusterSetup(t)
		const name = "tfrp-mock-cl-rpsql-rp"
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				integration.CreateStep(clusterAddr, gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true}), nil),
				integration.NoopReapplyStep(clusterAddr, gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, omitRpsqlBlock: true}), nil),
				{
					Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, omitRpsqlBlock: true, subnetName: "tfrp-subnet-b"}),
					ExpectError: regexp.MustCompile(`rpsql\s+is\s+set\s+on\s+the\s+cluster`),
				},
			},
		})
	})

	t.Run("connect accounts declared again after an update that omitted them", func(t *testing.T) {
		_, factories := clusterSetup(t)
		const name = "tfrp-mock-cl-rpcn-rp-s"
		tagged := func(o gcpBYOVPCOpts) gcpBYOVPCOpts { o.tags = `tags = { env = "dev" }`; return o }
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				integration.CreateStep(clusterAddr, gcpBYOVPCConfig(withSAs(name, "")), nil),
				integration.UpdateLeafStep(clusterAddr, gcpBYOVPCConfig(tagged(gcpBYOVPCOpts{name: name})), []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_service_account"), knownvalue.Null()),
				}),
				integration.RequiresReplaceStep(clusterAddr, gcpBYOVPCConfig(tagged(withSAs(name, "tfrp-subnet-b"))), []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_service_account").AtMapKey("email"), knownvalue.StringExact(connect)),
				}),
			},
		})
	})

	t.Run("connect accounts declared in config", func(t *testing.T) {
		_, factories := clusterSetup(t)
		const name = "tfrp-mock-cl-rpcn-rp-k"
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				integration.CreateStep(clusterAddr, gcpBYOVPCConfig(withSAs(name, "")), nil),
				integration.RequiresReplaceStep(clusterAddr, gcpBYOVPCConfig(withSAs(name, "tfrp-subnet-b")),
					[]statecheck.StateCheck{
						statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_service_account").AtMapKey("email"), knownvalue.StringExact(connect)),
						statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_operator_service_account").AtMapKey("email"), knownvalue.StringExact(operator)),
					}),
			},
		})
	})
}

// TestIntegration_Cluster_CMR_GCP_ConnectServiceAccounts_AtCreate pins that the
// service accounts set at create reach the control plane and read back.
func TestIntegration_Cluster_CMR_GCP_ConnectServiceAccounts_AtCreate(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		connect    = "rpcn@tfrp-proj.iam.gserviceaccount.com"
		connectAPI = "rpcn-api@tfrp-proj.iam.gserviceaccount.com"
		operator   = "rp-op@tfrp-proj.iam.gserviceaccount.com"
	)
	gcpPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: "tfrp-mock-cl-rpcn-sa-c", connectSAEmail: connect, connectAPISAEmail: connectAPI, operatorSAEmail: operator}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_service_account").AtMapKey("email"), knownvalue.StringExact(connect)),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_api_service_account").AtMapKey("email"), knownvalue.StringExact(connectAPI)),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_operator_service_account").AtMapKey("email"), knownvalue.StringExact(operator)),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_RpsqlClearedWhenDisabled pins the rpsql CMR
// leaves as unsettable while Redpanda SQL is off: the control plane nulls them
// on create and on every update of a disabled cluster, so a configured value
// could never read back.
func TestIntegration_Cluster_CMR_RpsqlClearedWhenDisabled(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-rpsql-off"
	gcpPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp")
	idSame := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, rpsqlDisabled: true}),
				ExpectError: regexp.MustCompile(`cannot\s+be\s+set\s+while`),
			},
			{
				Config:      awsBYOVPCConfig(awsBYOVPCOpts{name: name, rpsql: true, rpsqlDisabled: true}),
				ExpectError: regexp.MustCompile(`cannot\s+be\s+set\s+while`),
			},
			integration.CreateStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Dropping the leaves while Redpanda SQL stays on is a change the
			// control plane rejects, whichever mask path carries it.
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, omitRpsqlSA: true}),
				ExpectError: regexp.MustCompile("rpsql_service_account is immutable"),
			},
			// Disabling while keeping the leaves would plan values the control
			// plane then clears.
			{
				Config:      gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, rpsqlDisabled: true}),
				ExpectError: regexp.MustCompile(`cannot\s+be\s+set\s+while`),
			},
			integration.UpdateLeafStep(clusterAddr,
				gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsqlDisabled: true}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("rpsql_service_account"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("rpsql_api_service_account"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("rpsql_cloud_storage_bucket"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("rpsql_secret_manager_prefix"), knownvalue.Null()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_RpsqlBlockOmittedKeepsLeaves pins that a config
// which sets the rpsql_* CMR leaves but omits the rpsql block plans empty on a
// cluster with Redpanda SQL on: the block is Optional+Computed, so omitting it
// keeps enabled=true from state and the leaves stay required.
func TestIntegration_Cluster_CMR_RpsqlBlockOmittedKeepsLeaves(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-rpsql-noblk"
	full := gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true})
	noBlock := gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true, omitRpsqlBlock: true})
	rpsqlSAPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_service_account").AtMapKey("email")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, full, nil),
			integration.NoopReapplyStep(clusterAddr, noBlock, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("rpsql").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, rpsqlSAPath, knownvalue.StringExact("rpsql@tfrp-proj.iam.gserviceaccount.com")),
			}),
		},
	})
}

// TestIntegration_Cluster_CMR_BlockRemovalRejected pins that dropping the whole
// customer_managed_resources block from a BYOVPC cluster fails at plan. The
// control plane accepts the update, clears the in-place-updatable leaves, and
// keeps the rest, so the apply could never converge.
func TestIntegration_Cluster_CMR_BlockRemovalRejected(t *testing.T) {
	removed := regexp.MustCompile("customer_managed_resources cannot be removed")
	t.Run("gcp", func(t *testing.T) {
		_, factories := clusterSetup(t)
		const name = "tfrp-mock-cl-cmr-rm"
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				integration.CreateStep(clusterAddr, gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, operatorSAEmail: "rp-op@tfrp-proj.iam.gserviceaccount.com"}), nil),
				{Config: gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, omitCMR: true}), ExpectError: removed},
			},
		})
	})
	t.Run("aws", func(t *testing.T) {
		_, factories := clusterSetup(t)
		const name = "tfrp-mock-cl-cmr-rm"
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				integration.CreateStep(clusterAddr, awsBYOVPCConfig(awsBYOVPCOpts{name: name}), nil),
				{Config: awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitCMR: true}), ExpectError: removed},
			},
		})
	})
}

// TestIntegration_Cluster_CMR_AWS_ConnectPairRemovedTurnsConnectOff pins the
// only way a configuration turns Redpanda Connect off: leaving both Connect
// blocks out clears them on the cluster in place, and leaving out one alone
// is refused at plan. Declaring both again turns Connect back on in place.
func TestIntegration_Cluster_CMR_AWS_ConnectPairRemovedTurnsConnectOff(t *testing.T) {
	_, factories := clusterSetup(t)

	const (
		name      = "tfrp-mock-cl-rpcn-sg"
		connectSG = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-connect-kept"
	)
	awsPath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws")
	connectPath := awsPath.AtMapKey("redpanda_connect_security_group")
	profilePath := awsPath.AtMapKey("redpanda_connect_node_group_instance_profile")
	idSame := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, connectSGARN: connectSG}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath.AtMapKey("arn"), knownvalue.StringExact(connectSG)),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			{
				Config:      awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectSG: true}),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Remove\s+both\s+blocks`),
			},
			integration.UpdateLeafStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectSG: true, omitConnectProfile: true}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, profilePath, knownvalue.Null()),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsBYOVPCConfig(awsBYOVPCOpts{name: name, connectSGARN: connectSG}),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath.AtMapKey("arn"), knownvalue.StringExact(connectSG)),
					idSame.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_CMR_ConnectAccountsSetOutOfBandAreDrift pins that a
// Connect account set outside Terraform reads into state and that a config
// which never mentions it plans and applies its removal, as it does for any
// other value the configuration leaves out.
func TestIntegration_Cluster_CMR_ConnectAccountsSetOutOfBandAreDrift(t *testing.T) {
	t.Run("gcp", func(t *testing.T) {
		srv, factories := clusterSetup(t)

		const (
			connect    = "rpcn@tfrp-proj.iam.gserviceaccount.com"
			connectAPI = "rpcn-api@tfrp-proj.iam.gserviceaccount.com"
			operator   = "rp-op@tfrp-proj.iam.gserviceaccount.com"
		)
		cfg := gcpBYOVPCConfig(gcpBYOVPCOpts{name: "tfrp-mock-cl-rpcn-adopt"})
		gcpPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp")
		var id string

		create := integration.CreateStep(clusterAddr, cfg, nil)
		create.Check = captureClusterID(&id)
		drift := resource.TestStep{
			PreConfig: updateCMROutOfBand(t, srv, &id, &controlplanev1.CustomerManagedResourcesUpdate{
				CloudProvider: &controlplanev1.CustomerManagedResourcesUpdate_Gcp{Gcp: &controlplanev1.CustomerManagedResourcesUpdate_GCP{
					RedpandaConnectServiceAccount:    &controlplanev1.GCPServiceAccount{Email: connect},
					RedpandaConnectApiServiceAccount: &controlplanev1.GCPServiceAccount{Email: connectAPI},
					RedpandaOperatorServiceAccount:   &controlplanev1.GCPServiceAccount{Email: operator},
				}},
			},
				"customer_managed_resources.gcp.redpanda_connect_service_account", "customer_managed_resources.gcp.redpanda_connect_api_service_account", "customer_managed_resources.gcp.redpanda_operator_service_account"),
			RefreshState: true,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(clusterAddr, "customer_managed_resources.gcp.redpanda_connect_service_account.email", connect),
				resource.TestCheckResourceAttr(clusterAddr, "customer_managed_resources.gcp.redpanda_connect_api_service_account.email", connectAPI),
				resource.TestCheckResourceAttr(clusterAddr, "customer_managed_resources.gcp.redpanda_operator_service_account.email", operator),
			),
			ExpectNonEmptyPlan: true,
		}
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				create, drift,
				integration.UpdateLeafStep(clusterAddr, cfg, []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_service_account"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_connect_api_service_account"), knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, gcpPath.AtMapKey("redpanda_operator_service_account"), knownvalue.Null()),
				}),
			},
		})
	})

	t.Run("aws", func(t *testing.T) {
		srv, factories := clusterSetup(t)

		const (
			connectSG      = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-connect-ui"
			connectProfile = "arn:aws:iam::123456789012:instance-profile/tfrp-rp-connect-ng-ui"
		)
		cfg := awsBYOVPCConfig(awsBYOVPCOpts{name: "tfrp-mock-cl-rpcn-adopt", omitConnectSG: true, omitConnectProfile: true})
		connectPath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("redpanda_connect_security_group")
		profilePath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("redpanda_connect_node_group_instance_profile")
		var id string

		create := integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
			statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.Null()),
		})
		create.Check = captureClusterID(&id)
		drift := resource.TestStep{
			PreConfig: updateCMROutOfBand(t, srv, &id, &controlplanev1.CustomerManagedResourcesUpdate{
				CloudProvider: &controlplanev1.CustomerManagedResourcesUpdate_Aws{Aws: &controlplanev1.CustomerManagedResourcesUpdate_AWS{
					RedpandaConnectSecurityGroup:            &controlplanev1.AWSSecurityGroup{Arn: connectSG},
					RedpandaConnectNodeGroupInstanceProfile: &controlplanev1.AWSInstanceProfile{Arn: connectProfile},
				}},
			},
				"customer_managed_resources.aws.redpanda_connect_security_group", "customer_managed_resources.aws.redpanda_connect_node_group_instance_profile"),
			RefreshState: true,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(clusterAddr, "customer_managed_resources.aws.redpanda_connect_security_group.arn", connectSG),
				resource.TestCheckResourceAttr(clusterAddr, "customer_managed_resources.aws.redpanda_connect_node_group_instance_profile.arn", connectProfile),
			),
			ExpectNonEmptyPlan: true,
		}
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: factories,
			Steps: []resource.TestStep{
				create, drift,
				integration.UpdateLeafStep(clusterAddr, cfg, []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, connectPath, knownvalue.Null()),
					statecheck.ExpectKnownValue(clusterAddr, profilePath, knownvalue.Null()),
				}),
			},
		})
	})
}

// --- Class D: ImportRoundTrip ---

// TestIntegration_Cluster_ImportRoundTrip exercises ImportStatePassthroughID.
// The config includes a timeouts {} block as a regression re-pin: if id's
// UseStateForUnknown modifier regresses, the post-import re-plan would show
// id as Unknown and plan a destroy+create, causing ImportStateVerify to fail.
func TestIntegration_Cluster_ImportRoundTrip(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-d1"

	importCfg := fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true
  tags              = { env = "import" }

  maintenance_window_config = { day_hour = { day_of_week = "MONDAY", hour_of_day = 0 } }
  cloud_storage             = { skip_destroy = false }
}
`, name)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, importCfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("hour_of_day"),
					knownvalue.Int32Exact(0)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("cloud_storage").AtMapKey("skip_destroy"), knownvalue.Bool(false)),
			}),
			integration.ImportRoundTripStep(clusterAddr, nil, []string{"allow_deletion"}),
		},
	})
}

// --- Class E: ErrorPath ---

// TestIntegration_Cluster_ErrorPath_CreateFails injects codes.Internal on
// CreateCluster. The provider surfaces the error as "failed to create cluster".
func TestIntegration_Cluster_ErrorPath_CreateFails(t *testing.T) {
	srv, factories := clusterSetup(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.ErrorPathStep(srv,
				controlplanev1grpc.ClusterService_CreateCluster_FullMethodName,
				codes.Internal,
				awsDedicatedConfig("tfrp-mock-cl-ep-create"),
				"failed to create cluster",
			),
		},
	})
}

// TestIntegration_Cluster_ErrorPath_ReadFails_NotFound deletes the cluster out
// of band after a successful Create, so GetCluster answers NotFound. The
// provider's Read calls RemoveResource; the next plan re-creates. The cluster
// is really removed, not just reported missing, because a cluster the control
// plane still holds would keep its network from being deleted at teardown.
func TestIntegration_Cluster_ErrorPath_ReadFails_NotFound(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-ep-notfound"
	cfg := awsDedicatedConfig(name)
	var clusterID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			func() resource.TestStep {
				s := integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				})
				s.Check = func(st *terraform.State) error {
					clusterID = st.RootModule().Resources[clusterAddr].Primary.ID
					return nil
				}
				return s
			}(),
			{
				PreConfig: func() {
					if _, err := srv.Cluster.DeleteCluster(context.Background(), &controlplanev1.DeleteClusterRequest{Id: clusterID}); err != nil {
						t.Fatalf("PreConfig: delete cluster out of band: %v", err)
					}
				},
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(clusterAddr, plancheck.ResourceActionCreate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				},
			},
		},
	})
}

// TestIntegration_Cluster_ErrorPath_ReadFails_Internal injects codes.Internal on
// GetCluster after a successful Create. Non-NotFound errors surface as
// "failed to read cluster" diagnostics.
func TestIntegration_Cluster_ErrorPath_ReadFails_Internal(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-ep-readfail"
	cfg := awsDedicatedConfig(name)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
			}),
			{
				PreConfig: func() {
					srv.OverrideOnce(
						controlplanev1grpc.ClusterService_GetCluster_FullMethodName,
						status.Error(codes.Internal, "synthetic read failure"),
					)
				},
				Config:      cfg,
				ExpectError: regexp.MustCompile("failed to read cluster"),
			},
		},
	})
}

// TestIntegration_Cluster_ErrorPath_UpdateFails injects codes.Internal on
// UpdateCluster after a successful Create. The provider surfaces "failed to
// send cluster update request".
func TestIntegration_Cluster_ErrorPath_UpdateFails(t *testing.T) {
	srv, factories := clusterSetup(t)

	const (
		nameA = "tfrp-mock-cl-ep-update-a"
		nameB = "tfrp-mock-cl-ep-update-b"
	)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, awsDedicatedConfig(nameA), []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(nameA)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
			}),
			{
				PreConfig: func() {
					srv.OverrideOnce(
						controlplanev1grpc.ClusterService_UpdateCluster_FullMethodName,
						status.Error(codes.Internal, "synthetic update failure"),
					)
				},
				Config:      awsDedicatedConfig(nameB),
				ExpectError: regexp.MustCompile("failed to send cluster update request"),
			},
		},
	})
}

// TestIntegration_Cluster_ErrorPath_DeleteFails injects codes.Internal on
// DeleteCluster. The provider surfaces "failed to delete cluster".
func TestIntegration_Cluster_ErrorPath_DeleteFails(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-ep-delfail"
	cfg := awsDedicatedConfig(name)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
			}),
			{
				PreConfig: func() {
					srv.OverrideOnce(
						controlplanev1grpc.ClusterService_DeleteCluster_FullMethodName,
						status.Error(codes.Internal, "synthetic delete failure"),
					)
				},
				Config:      cfg,
				Destroy:     true,
				ExpectError: regexp.MustCompile("failed to delete cluster"),
			},
		},
	})
}

// TestIntegration_Cluster_ErrorPath_AllowDeletionBlocked creates a cluster with
// allow_deletion=false. Destroy fails at the provider-side guard with "cluster
// deletion not allowed". A third step flips to allow_deletion=true so the
// framework cleanup destroy can proceed.
func TestIntegration_Cluster_ErrorPath_AllowDeletionBlocked(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-ep-nodeletion"

	noDeleteCfg := fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = false
}
`, name)

	allowDeleteCfg := fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true
}
`, name)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: noDeleteCfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				Check: resource.TestCheckResourceAttrSet(clusterAddr, "id"),
			},
			{
				Config:      noDeleteCfg,
				Destroy:     true,
				ExpectError: regexp.MustCompile("cluster deletion not allowed"),
			},
			{
				Config: allowDeleteCfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				Check: resource.TestCheckResourceAttrSet(clusterAddr, "id"),
			},
		},
	})
}

// TestIntegration_Cluster_ErrorPath_BYOVPC_NonPrivateConnectionType exercises the
// RequirePrivateConnectionValidator: customer_managed_resources set +
// connection_type="public" is rejected at plan time.
func TestIntegration_Cluster_ErrorPath_BYOVPC_NonPrivateConnectionType(t *testing.T) {
	_, factories := clusterSetup(t)

	invalidCfg := `
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "byoc"
  customer_managed_resources = {
    aws = {
      management_bucket = { arn = "arn:aws:s3:::tfrp-bv-mgmt" }
      dynamodb_table    = { arn = "arn:aws:dynamodb:us-east-1:123456789012:table/tfrp-bv-ddb" }
      vpc               = { arn = "arn:aws:ec2:us-east-1:123456789012:vpc/vpc-0abc1234def56789a" }
      private_subnets   = { arns = ["arn:aws:ec2:us-east-1:123456789012:subnet/subnet-0abc1234def56789a"] }
    }
  }
}

resource "redpanda_cluster" "test" {
  name              = "tfrp-mock-cl-ep-byovpc-pub"
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "byoc"
  connection_type   = "public"
  allow_deletion    = true
  customer_managed_resources = {
    aws = {
      agent_instance_profile                   = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-agent" }
      cloud_storage_bucket                     = { arn = "arn:aws:s3:::tfrp-cloud-storage" }
      cluster_security_group                   = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-cluster" }
      connectors_node_group_instance_profile   = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-connectors-ng" }
      connectors_security_group                = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-connectors" }
      k8s_cluster_role                         = { arn = "arn:aws:iam::123456789012:role/tfrp-k8s-cluster" }
      node_security_group                      = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-nodes" }
      permissions_boundary_policy              = { arn = "arn:aws:iam::123456789012:policy/tfrp-permissions-boundary" }
      redpanda_agent_security_group            = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-agent" }
      redpanda_node_group_instance_profile     = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-rp-ng" }
      redpanda_node_group_security_group       = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-ng" }
      utility_node_group_instance_profile      = { arn = "arn:aws:iam::123456789012:instance-profile/tfrp-utility-ng" }
      utility_security_group                   = { arn = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-utility" }
    }
  }
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:      invalidCfg,
				ExpectError: regexp.MustCompile(`connection_type must be`),
			},
		},
	})
}

// --- Class F: NestedMatrix Dense ---

// TestIntegration_Cluster_NestedMatrix_AWSPrivateLink_Dense fully populates the
// aws_private_link block (allowed_principals, connect_console, enabled, plus the
// user-settable supported_regions) and verifies it round-trips via Create +
// NoopReapply. The empty plan on the Noop step is the load-bearing guard that
// the Optional+Computed supported_regions value persists without plan churn.
func TestIntegration_Cluster_NestedMatrix_AWSPrivateLink_Dense(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-f1"
	cfg := awsDedicatedConfig(name,
		`aws_private_link = {
    enabled            = true
    connect_console    = true
    allowed_principals = ["arn:aws:iam::123456789012:user/test-user", "arn:aws:iam::123456789012:role/test-role"]
    supported_regions  = ["us-east-1", "us-west-2"]
  }`,
	)

	supportedRegions := knownvalue.ListExact([]knownvalue.Check{
		knownvalue.StringExact("us-east-1"),
		knownvalue.StringExact("us-west-2"),
	})

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("connect_console"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("allowed_principals"),
					knownvalue.ListExact([]knownvalue.Check{
						knownvalue.StringExact("arn:aws:iam::123456789012:user/test-user"),
						knownvalue.StringExact("arn:aws:iam::123456789012:role/test-role"),
					})),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("supported_regions"), supportedRegions),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg+`
data "redpanda_cluster" "test" {
  id = redpanda_cluster.test.id
}
`, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("connect_console"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("aws_private_link").AtMapKey("supported_regions"), supportedRegions),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				// Datasource read surfaces the same private-link block.
				statecheck.ExpectKnownValue("data.redpanda_cluster.test",
					tfjsonpath.New("aws_private_link").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue("data.redpanda_cluster.test",
					tfjsonpath.New("aws_private_link").AtMapKey("supported_regions"), supportedRegions),
			}),
		},
	})
}

// TestIntegration_Cluster_NestedMatrix_GCPPrivateServiceConnect_Dense fully populates
// the gcp_private_service_connect block. The empty plan on the Noop step is
// the load-bearing assertion that ModifyPlan and UseNonNullStateForUnknown on
// status sub-fields keep the plan clean.
func TestIntegration_Cluster_NestedMatrix_GCPPrivateServiceConnect_Dense(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-f2"
	cfg := gcpDedicatedConfig(name,
		`gcp_private_service_connect = {
    enabled               = true
    global_access_enabled = true
    consumer_accept_list  = [{ source = "my-gcp-project-id" }, { source = "another-project" }]
  }`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("gcp_private_service_connect").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("gcp_private_service_connect").AtMapKey("global_access_enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("gcp_private_service_connect").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_NestedMatrix_HTTPProxy_Dense fully populates http_proxy
// including mtls and sasl sub-blocks.
func TestIntegration_Cluster_NestedMatrix_HTTPProxy_Dense(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-f3"
	cfg := awsDedicatedConfig(name,
		`http_proxy = {
    mtls = { enabled = true }
    sasl = { enabled = true }
  }`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("http_proxy").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("http_proxy").AtMapKey("sasl").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("http_proxy").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("http_proxy").AtMapKey("sasl").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_NestedMatrix_KafkaAPI_Dense fully populates kafka_api
// including mtls and sasl sub-blocks.
func TestIntegration_Cluster_NestedMatrix_KafkaAPI_Dense(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-f4"
	cfg := awsDedicatedConfig(name,
		`kafka_api = {
    mtls = { enabled = true }
    sasl = { enabled = true }
  }`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("kafka_api").AtMapKey("sasl").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("kafka_api").AtMapKey("sasl").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
		},
	})
}

// TestIntegration_Cluster_NestedMatrix_SchemaRegistry_Dense fully populates
// schema_registry including the mtls sub-block.
func TestIntegration_Cluster_NestedMatrix_SchemaRegistry_Dense(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-f5"
	cfg := awsDedicatedConfig(name,
		`schema_registry = {
    mtls = { enabled = true }
  }`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("schema_registry").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("schema_registry").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			// An explicit enabled = false is a user value, not the echo: it
			// wins over the carried state and plans clean afterwards.
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `schema_registry = {
    mtls = { enabled = false }
  }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("schema_registry").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(false)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_NestedMatrix_CloudStorage_Dense populates
// cloud_storage.skip_destroy=true (the only mutable leaf; aws/gcp sub-objects
// are Computed-only). Verifies the flag round-trips via Create + Noop.
func TestIntegration_Cluster_NestedMatrix_CloudStorage_Dense(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-f6"
	cfg := awsDedicatedConfig(name,
		`cloud_storage = { skip_destroy = true }`,
	)

	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("cloud_storage").AtMapKey("skip_destroy"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr,
					tfjsonpath.New("cloud_storage").AtMapKey("skip_destroy"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
				idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
			}),
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `cloud_storage = { skip_destroy = false }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("cloud_storage").AtMapKey("skip_destroy"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_OptionalComputed_MaintenanceWindowHour covers the
// Optional+Computed contract for hour_of_day: a server-supplied default is
// adopted when config omits the field and stays stable across re-apply, and a
// later config value overrides a differing remote default.
func TestIntegration_Cluster_OptionalComputed_MaintenanceWindowHour(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-oc1"

	srv.Cluster.CreateMutator = func(cl *controlplanev1.Cluster) {
		if dh := cl.GetMaintenanceWindowConfig().GetDayHour(); dh != nil {
			dh.HourOfDay = 9
		}
	}

	hourPath := tfjsonpath.New("maintenance_window_config").AtMapKey("day_hour").AtMapKey("hour_of_day")
	nullHour := awsDedicatedConfig(name, `maintenance_window_config = { day_hour = { day_of_week = "MONDAY" } }`)
	setHour := awsDedicatedConfig(name, `maintenance_window_config = { day_hour = { day_of_week = "MONDAY", hour_of_day = 3 } }`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, nullHour, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, hourPath, knownvalue.Int32Exact(9)),
			}),
			integration.NoopReapplyStep(clusterAddr, nullHour, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, hourPath, knownvalue.Int32Exact(9)),
			}),
			integration.UpdateLeafStep(clusterAddr, setHour, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, hourPath, knownvalue.Int32Exact(3)),
			}),
		},
	})
}

// TestIntegration_Cluster_OptionalComputed_CloudStorageSkipDestroy covers the
// Optional+Computed contract for skip_destroy: a server-supplied default is
// adopted when config omits the field and stays stable across re-apply, and a
// later config value overrides a differing remote default.
func TestIntegration_Cluster_OptionalComputed_CloudStorageSkipDestroy(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-oc2"

	srv.Cluster.CreateMutator = func(cl *controlplanev1.Cluster) {
		cl.CloudStorage = &controlplanev1.Cluster_CloudStorage{SkipDestroy: true}
	}

	skipPath := tfjsonpath.New("cloud_storage").AtMapKey("skip_destroy")
	noStorage := awsDedicatedConfig(name)
	setFalse := awsDedicatedConfig(name, `cloud_storage = { skip_destroy = false }`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, noStorage, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, skipPath, knownvalue.Bool(true)),
			}),
			integration.NoopReapplyStep(clusterAddr, noStorage, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, skipPath, knownvalue.Bool(true)),
			}),
			integration.UpdateLeafStep(clusterAddr, setFalse, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, skipPath, knownvalue.Bool(false)),
			}),
		},
	})
}

// TestIntegration_Cluster_NullPscNatSubnetName_Repro omits psc_nat_subnet_name
// from the GCP CMR block; the Optional-only string leaf must stay null across
// create and re-apply rather than materializing an empty string.
func TestIntegration_Cluster_NullPscNatSubnetName_Repro(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-nullpsc"
	cfg := gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, subnetName: "tfrp-subnet-nullpsc"})

	pscPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("psc_nat_subnet_name")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, pscPath, knownvalue.Null()),
			}),
			integration.NoopReapplyStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, pscPath, knownvalue.Null()),
			}),
		},
	})
}

// TestIntegration_Cluster_UpdateLeaf_RedpandaConnect_CidrPorts exercises the
// full create → update → clear lifecycle for
// redpanda_connect.allowed_destination_cidr_ports. Proves that the LeafExpansion
// for "redpanda_connect" sends the granular mask path, the fake applies the
// update, and the provider round-trips the list through Flatten correctly.
func TestIntegration_Cluster_UpdateLeaf_RedpandaConnect_CidrPorts(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-rc-cidr"

	idPreserved := statecheck.CompareValue(compare.ValuesSame())
	cidrPath := tfjsonpath.New("redpanda_connect").AtMapKey("allowed_destination_cidr_ports")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			// Create: set two CIDR+port rules.
			integration.CreateStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_connect = {
    allowed_destination_cidr_ports = [
      { cidr = "10.0.0.0/16", port_start = 5432 },
      { cidr = "20.0.0.0/16", port_start = 5432, port_end = 5500 },
    ]
  }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, cidrPath,
						knownvalue.ListSizeExact(2)),
					// Verify per-entry field values round-trip correctly.
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(0).AtMapKey("cidr"),
						knownvalue.StringExact("10.0.0.0/16")),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(0).AtMapKey("port_start"),
						knownvalue.Int32Exact(5432)),
					// Server-echo contract: the control plane normalizes
					// port_end=0 to port_start on every read (cloudv2
					// cidrPortsInternalToPublic); the fake mirrors it.
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(0).AtMapKey("port_end"),
						knownvalue.Int32Exact(5432)),
					statecheck.ExpectKnownValue(clusterAddr,
						tfjsonpath.New("redpanda_connect").AtMapKey("version"),
						knownvalue.StringExact("mock-connect-v1")),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(1).AtMapKey("cidr"),
						knownvalue.StringExact("20.0.0.0/16")),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(1).AtMapKey("port_start"),
						knownvalue.Int32Exact(5432)),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(1).AtMapKey("port_end"),
						knownvalue.Int32Exact(5500)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Update: remove one rule (list shrinks to 1).
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_connect = {
    allowed_destination_cidr_ports = [
      { cidr = "10.0.0.0/16", port_start = 5432 },
    ]
  }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, cidrPath,
						knownvalue.ListSizeExact(1)),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(0).AtMapKey("cidr"),
						knownvalue.StringExact("10.0.0.0/16")),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(0).AtMapKey("port_start"),
						knownvalue.Int32Exact(5432)),
					statecheck.ExpectKnownValue(clusterAddr,
						cidrPath.AtSliceIndex(0).AtMapKey("port_end"),
						knownvalue.Int32Exact(5432)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Update: clear all rules (empty list).
			integration.UpdateLeafStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_connect = {
    allowed_destination_cidr_ports = []
  }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, cidrPath,
						knownvalue.ListSizeExact(0)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Noop: verify plan stabilizes at the empty state.
			integration.NoopReapplyStep(clusterAddr,
				awsDedicatedConfig(name, `redpanda_connect = {
    allowed_destination_cidr_ports = []
  }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, cidrPath,
						knownvalue.ListSizeExact(0)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			// Import: verify redpanda_connect data survives an import.
			integration.ImportRoundTripStep(clusterAddr, nil, []string{"allow_deletion"}),
		},
	})
}

// TestIntegration_Cluster_CidrPortInvalidRange verifies that port_end < port_start
// is rejected at plan time by the proto-driven ConfigValidator, before any API
// call is made. Uses UnitTest so TF_ACC is not required.
func TestIntegration_Cluster_CidrPortInvalidRange(t *testing.T) {
	_, factories := clusterSetup(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			// Explicit port_end=0 is a plan-time error: the control plane
			// stores 0 but echoes port_end=port_start on read, so a known 0
			// in the plan can never survive apply. Omit port_end for a
			// single-port rule. (Ordered first: the framework's post-test
			// destroy re-plans the last step's config, and attribute
			// validators run on that path while ConfigValidators do not.)
			{
				Config: awsDedicatedConfig("explicit-zero", `redpanda_connect = {
    allowed_destination_cidr_ports = [
      { cidr = "10.0.0.0/16", port_start = 5432, port_end = 0 },
    ]
  }`),
				ExpectError: regexp.MustCompile(`port_end value\s+must be at least 1`),
			},
			{
				Config: awsDedicatedConfig("invalid-range", `redpanda_connect = {
    allowed_destination_cidr_ports = [
      { cidr = "10.0.0.0/16", port_start = 5432, port_end = 5431 },
    ]
  }`),
				ExpectError: regexp.MustCompile(`port_end must be 0`),
			},
		},
	})
}

// awsDedicatedNoConnTypeConfig is awsDedicatedConfig without connection_type,
// for dual-listener configs (the control plane rejects connection_type set
// alongside connections).
func awsDedicatedNoConnTypeConfig(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  allow_deletion    = true%s
}
`, name, body)
}

// azureDedicatedNoConnTypeConfig is azureDedicatedConfig without connection_type.
func azureDedicatedNoConnTypeConfig(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "azure"
  region            = "eastus"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "azure"
  region            = "eastus"
  zones             = ["eastus-az1"]
  throughput_tier   = "tier-1-azure-v3-x86"
  cluster_type      = "dedicated"
  allow_deletion    = true%s
}
`, name, body)
}

const dualSaslConns = `connections = [
      { type = "public",  auth = { mode = "sasl" } },
      { type = "private", auth = { mode = "sasl" } },
    ]`

const testCAPem = `-----BEGIN CERTIFICATE-----\nMIIBkTCB+w==\n-----END CERTIFICATE-----`

// dualAllServices returns the three service blocks each carrying conns.
func dualAllServices(conns string) []string {
	return []string{
		"kafka_api = {\n    " + conns + "\n  }",
		"http_proxy = {\n    " + conns + "\n  }",
		"schema_registry = {\n    " + conns + "\n  }",
	}
}

// TestIntegration_Cluster_DualListenerConnections exercises dual listener mode:
// create with public+private SASL connections on all three services (no
// connection_type), verify the projected entries and per-listener endpoints,
// then switch the kafka public connection to mTLS in place and verify the
// endpoint survives the auth switch (the control plane renames the listener,
// preserving its DNS).
func TestIntegration_Cluster_DualListenerConnections(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-dual"
	kafkaConns := tfjsonpath.New("kafka_api").AtMapKey("connections")
	proxyConns := tfjsonpath.New("http_proxy").AtMapKey("connections")
	srConns := tfjsonpath.New("schema_registry").AtMapKey("connections")

	idPreserved := statecheck.CompareValue(compare.ValuesSame())
	pubEndpointPreserved := statecheck.CompareValue(compare.ValuesSame())

	kafkaMTLSSwitch := []string{
		`kafka_api = {
    mtls = {
      enabled             = true
      ca_certificates_pem = ["` + testCAPem + `"]
    }
    connections = [
      { type = "public",  auth = { mode = "mtls" } },
      { type = "private", auth = { mode = "sasl" } },
    ]
  }`,
		"http_proxy = {\n    " + dualSaslConns + "\n  }",
		"schema_registry = {\n    " + dualSaslConns + "\n  }",
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns, knownvalue.ListSizeExact(2)),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("sasl")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("sasl")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("endpoint"), knownvalue.StringExact("mock-broker-0-pub-sasl.mock.redpanda.cloud:9092")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("endpoint"), knownvalue.StringExact("mock-broker-0-prv-sasl.mock.redpanda.cloud:9092")),
					statecheck.ExpectKnownValue(clusterAddr, proxyConns, knownvalue.ListSizeExact(2)),
					statecheck.ExpectKnownValue(clusterAddr, proxyConns.AtSliceIndex(0).AtMapKey("type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, proxyConns.AtSliceIndex(0).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("sasl")),
					statecheck.ExpectKnownValue(clusterAddr, proxyConns.AtSliceIndex(0).AtMapKey("endpoint"), knownvalue.StringExact("https://mock-pub-sasl.http-proxy.redpanda.cloud")),
					statecheck.ExpectKnownValue(clusterAddr, srConns, knownvalue.ListSizeExact(2)),
					statecheck.ExpectKnownValue(clusterAddr, srConns.AtSliceIndex(0).AtMapKey("type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, srConns.AtSliceIndex(0).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("sasl")),
					statecheck.ExpectKnownValue(clusterAddr, srConns.AtSliceIndex(0).AtMapKey("endpoint"), knownvalue.StringExact("https://mock-pub-sasl.schema-registry.redpanda.cloud")),
					// A dual cluster reads back connection_type "private"
					// (cloudv2 getConnectionType: any private listener wins).
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					// No config block, no mTLS listener: every service echoes the
					// control plane's disabled mtls block and the plan stays empty.
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("http_proxy").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("schema_registry").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(false)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
					pubEndpointPreserved.AddStateValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("endpoint")),
				}),
			integration.NoopReapplyStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, kafkaMTLSSwitch...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("mtls")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("sasl")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
					// The renamed listener keeps its DNS: same endpoint as the
					// SASL listener it replaced.
					pubEndpointPreserved.AddStateValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("endpoint")),
				}),
			// Import while state order matches server order: import has no
			// prior state to reorder against, so it lands in server order by
			// design (a reordered config converges on the next apply).
			integration.ImportRoundTripStep(clusterAddr, nil, []string{"allow_deletion"}),
			// Reorder the config lists (private first). The fake echoes the
			// STORED listener order (public first, like the control plane), so
			// this step passes only if flatten reorders the echo to config
			// order by the (type, auth.mode) key.
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name,
					`kafka_api = {
    mtls = {
      enabled             = true
      ca_certificates_pem = ["`+testCAPem+`"]
    }
    connections = [
      { type = "private", auth = { mode = "sasl" } },
      { type = "public",  auth = { mode = "mtls" } },
    ]
  }`,
					`http_proxy = {
    connections = [
      { type = "private", auth = { mode = "sasl" } },
      { type = "public",  auth = { mode = "sasl" } },
    ]
  }`,
					`schema_registry = {
    connections = [
      { type = "private", auth = { mode = "sasl" } },
      { type = "public",  auth = { mode = "sasl" } },
    ]
  }`),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("mtls")),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
					// Same public listener, now at index 1; endpoint unchanged.
					pubEndpointPreserved.AddStateValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("endpoint")),
				}),
		},
	})
}

// TestIntegration_Cluster_DualListener_DropAuthSibling pins the control
// plane's reconcile when a service drops one of two auth modes on the same
// network type: the survivor keeps its own endpoint, which the plan pins from
// state.
func TestIntegration_Cluster_DualListener_DropAuthSibling(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-drop-sibling"
	kafkaConns := tfjsonpath.New("kafka_api").AtMapKey("connections")
	const mtlsEndpoint = "mock-broker-0-pub-mtls.mock.redpanda.cloud:9092"

	kafkaBothAuth := `kafka_api = {
    mtls = {
      enabled             = true
      ca_certificates_pem = ["` + testCAPem + `"]
    }
    connections = [
      { type = "public", auth = { mode = "sasl" } },
      { type = "public", auth = { mode = "mtls" } },
    ]
  }`
	kafkaMTLSOnly := `kafka_api = {
    mtls = {
      enabled             = true
      ca_certificates_pem = ["` + testCAPem + `"]
    }
    connections = [
      { type = "public", auth = { mode = "mtls" } },
    ]
  }`
	others := []string{
		"http_proxy = {\n    " + publicOnlySaslConns + "\n  }",
		"schema_registry = {\n    " + publicOnlySaslConns + "\n  }",
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, append([]string{kafkaBothAuth}, others...)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns, knownvalue.ListSizeExact(2)),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("mtls")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(1).AtMapKey("endpoint"), knownvalue.StringExact(mtlsEndpoint)),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, append([]string{kafkaMTLSOnly}, others...)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns, knownvalue.ListSizeExact(1)),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("auth").AtMapKey("mode"), knownvalue.StringExact("mtls")),
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns.AtSliceIndex(0).AtMapKey("endpoint"), knownvalue.StringExact(mtlsEndpoint)),
				}),
		},
	})
}

// publicOnlySaslConns is the single-listener starting point for topology
// transition tests.
const publicOnlySaslConns = `connections = [
      { type = "public", auth = { mode = "sasl" } },
    ]`

// awsByocConfig is a legacy (connection_type "public") BYOC cluster config,
// the starting point for legacy-to-dual migration tests.
func awsByocConfig(name string, extra ...string) string {
	return awsByocLegacyConfig(name, "public", extra...)
}

// awsByocLegacyConfig is a legacy BYOC cluster config with the given
// connection_type.
func awsByocLegacyConfig(name, connType string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "byoc"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "byoc"
  connection_type   = %q
  allow_deletion    = true%s
}
`, name, connType, body)
}

// awsByocNoConnTypeConfig is awsByocConfig without connection_type, the
// certified envelope for dual listener mode.
func awsByocNoConnTypeConfig(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  cluster_type      = "byoc"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "byoc"
  allow_deletion    = true%s
}
`, name, body)
}

// gcpDedicatedConfigNoConnType is gcpDedicatedConfig without connection_type,
// for envelope rejection tests (connection_type would trip the
// cannot-be-set-together rule first).
func gcpDedicatedConfigNoConnType(name string, extra ...string) string {
	body := ""
	for _, e := range extra {
		body += "\n  " + e
	}
	return fmt.Sprintf(`
provider "redpanda" {}

resource "redpanda_resource_group" "test" {
  name = "tfrp-mock-cl-rg"
}

resource "redpanda_network" "test" {
  name              = "tfrp-mock-cl-net"
  resource_group_id = redpanda_resource_group.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  cluster_type      = "dedicated"
  cidr_block        = "10.0.0.0/20"
}

resource "redpanda_cluster" "test" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "gcp"
  region            = "us-central1"
  zones             = ["us-central1-a"]
  throughput_tier   = "tier-1-gcp-um4g"
  cluster_type      = "dedicated"
  allow_deletion    = true%s
}
`, name, body)
}

// TestIntegration_Cluster_Connections_TopologyDecisionRequired pins the
// plan-time gate replacing connection_type's dropped Required: a config with
// neither connection_type nor connections must not silently create a cluster
// whose exposure the user never chose (UNSPECIFIED resolves toward public
// listeners server-side).
func TestIntegration_Cluster_Connections_TopologyDecisionRequired(t *testing.T) {
	_, factories := clusterSetup(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:      awsDedicatedNoConnTypeConfig("no-topology"),
				ExpectError: regexp.MustCompile(`(?s)set\s+connection_type\s+or\s+configure\s+connections`),
			},
		},
	})
}

// TestIntegration_Cluster_Connections_EmptyEnumRejected pins that "" is not a
// valid connections type or auth.mode: it buckets as public/unset downstream
// and, unguarded, fails only at apply.
func TestIntegration_Cluster_Connections_EmptyEnumRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: awsByocNoConnTypeConfig("empty-type",
					dualAllServices(`connections = [
      { type = "", auth = { mode = "sasl" } },
      { type = "private", auth = { mode = "sasl" } },
    ]`)...),
				ExpectError: regexp.MustCompile(`(?s)type value must be one\s+of`),
			},
			{
				Config: awsByocNoConnTypeConfig("empty-mode",
					dualAllServices(`connections = [
      { type = "public", auth = { mode = "" } },
      { type = "private", auth = { mode = "sasl" } },
    ]`)...),
				ExpectError: regexp.MustCompile(`(?s)mode value must be one\s+of`),
			},
		},
	})
}

// TestIntegration_Cluster_Connections_EnvelopeRejected pins the certified
// envelope for dual listener mode: AWS BYOC only. The cloud API rejects only
// Azure, so without this gate a GCP or Dedicated config passes plan and apply
// and comes up broken/uncertified.
func TestIntegration_Cluster_Connections_EnvelopeRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: gcpDedicatedConfigNoConnType("envelope-gcp",
					dualAllServices(dualSaslConns)...),
				ExpectError: regexp.MustCompile(`(?s)supported only on AWS\s+BYOC`),
			},
			{
				Config: awsDedicatedNoConnTypeConfig("envelope-dedicated",
					dualAllServices(dualSaslConns)...),
				ExpectError: regexp.MustCompile(`(?s)supported only on AWS\s+BYOC`),
			},
		},
	})
}

// TestIntegration_Cluster_Connections_UnknownLeafDefers pins that the
// connections validators defer on unknown leaves instead of raising false
// positives: a type driven by another resource's computed attribute is
// unknown at plan and must not trip the cross-service topology rule.
func TestIntegration_Cluster_Connections_UnknownLeafDefers(t *testing.T) {
	_, factories := clusterSetup(t)

	kafkaUnknownType := `kafka_api = {
    connections = [
      { type = "public", auth = { mode = "sasl" } },
      { type = length(redpanda_resource_group.aux.id) >= 0 ? "private" : "private", auth = { mode = "sasl" } },
    ]
  }`
	aux := `
resource "redpanda_resource_group" "aux" {
  name = "tfrp-mock-cl-rg-aux"
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig("unknown-leaf",
					kafkaUnknownType,
					"http_proxy = {\n    "+dualSaslConns+"\n  }",
					"schema_registry = {\n    "+dualSaslConns+"\n  }")+aux,
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(2)),
				}),
		},
	})
}

// TestIntegration_Cluster_DualListener_PublicOnlyToDual pins the
// connection_type echo re-plan: adding a private connection to a public-only
// dual cluster flips the server-derived connection_type from "public" to
// "private", so the plan must not carry the prior state value as known.
func TestIntegration_Cluster_DualListener_PublicOnlyToDual(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-dual-topo"
	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(publicOnlySaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(1)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(2)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.NoopReapplyStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_DualListener_LegacyMigration pins the
// deprecation-recommended migration path: a legacy connection_type="public"
// cluster moves to config-managed connections including a private listener.
// The server re-derives connection_type "private"; the carried echo must not
// fail the apply.
func TestIntegration_Cluster_DualListener_LegacyMigration(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-dual-migrate"
	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocConfig(name),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("public")),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(2)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.NoopReapplyStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_DualListener_SASLEchoFlip pins the per-service sasl
// echo re-plan: switching every kafka connection from SASL to mTLS flips the
// server-projected kafka_api.sasl.enabled to false, so the plan must not carry
// the prior echo as known.
func TestIntegration_Cluster_DualListener_SASLEchoFlip(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-dual-saslflip"
	idPreserved := statecheck.CompareValue(compare.ValuesSame())

	kafkaAllMTLS := []string{
		`kafka_api = {
    mtls = {
      enabled             = true
      ca_certificates_pem = ["` + testCAPem + `"]
    }
    connections = [
      { type = "public",  auth = { mode = "mtls" } },
      { type = "private", auth = { mode = "mtls" } },
    ]
  }`,
		"http_proxy = {\n    " + dualSaslConns + "\n  }",
		"schema_registry = {\n    " + dualSaslConns + "\n  }",
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("sasl").AtMapKey("enabled"), knownvalue.Bool(true)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, kafkaAllMTLS...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("sasl").AtMapKey("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled"), knownvalue.Bool(true)),
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
			integration.NoopReapplyStep(clusterAddr,
				awsByocNoConnTypeConfig(name, kafkaAllMTLS...),
				[]statecheck.StateCheck{
					idPreserved.AddStateValue(clusterAddr, tfjsonpath.New("id")),
				}),
		},
	})
}

// TestIntegration_Cluster_Connections_DualRemovalRejected pins that removing
// connections from a dual cluster's config is never silent: the bare removal
// trips the plan-time topology gate, and the dual->legacy attempt (swapping
// connections for a matching connection_type) trips the connections-managed
// guard instead of applying as a no-op that changes nothing.
func TestIntegration_Cluster_Connections_DualRemovalRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-dual-removal"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
				}),
			{
				// Bare removal: neither connection_type nor connections.
				Config:      awsByocNoConnTypeConfig(name),
				ExpectError: regexp.MustCompile(`(?s)set\s+connection_type\s+or\s+configure\s+connections`),
			},
			{
				// Dual->legacy attempt: connections dropped, connection_type
				// set to the projected value. Without the guard this is a
				// silent empty plan.
				Config:      awsByocLegacyConfig(name, "private"),
				ExpectError: regexp.MustCompile(`(?s)managed\s+through\s+connections.*not\s+supported`),
			},
			// Valid config last: the post-test destroy re-plans the final
			// step's config.
			{
				Config:   awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				PlanOnly: true,
			},
		},
	})
}

// privateOnlySaslConns is the private-only counterpart of publicOnlySaslConns.
const privateOnlySaslConns = `connections = [
      { type = "private", auth = { mode = "sasl" } },
    ]`

// TestIntegration_Cluster_Connections_PrivateOnlyGainsPublicRejected pins the
// plan-time guard for the one topology transition the control plane cannot
// perform in place: a private-only cluster gaining public listeners. The rule
// depends on stored cluster state, so ValidateConfig cannot see it; the
// guard lives in ModifyPlan, which can.
func TestIntegration_Cluster_Connections_PrivateOnlyGainsPublicRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	const legacyName = "tfrp-mock-cl-prv-legacy"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			// Legacy private cluster -> dual public+private.
			integration.CreateStep(clusterAddr, awsByocLegacyConfig(legacyName, "private"), []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
			}),
			{
				Config:      awsByocNoConnTypeConfig(legacyName, dualAllServices(dualSaslConns)...),
				ExpectError: regexp.MustCompile(`(?s)private-only.*cannot\s+gain\s+public\s+listeners`),
			},
			// Valid config last for the destroy re-plan.
			{
				Config:   awsByocLegacyConfig(legacyName, "private"),
				PlanOnly: true,
			},
		},
	})
}

// TestIntegration_Cluster_Connections_DualPrivateOnlyGainsPublicRejected is
// the connections-managed variant: a dual cluster created private-only also
// cannot gain public listeners in place.
func TestIntegration_Cluster_Connections_DualPrivateOnlyGainsPublicRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-prv-dual"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(privateOnlySaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(1)),
				}),
			{
				Config:      awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				ExpectError: regexp.MustCompile(`(?s)private-only.*cannot\s+gain\s+public\s+listeners`),
			},
			{
				Config:   awsByocNoConnTypeConfig(name, dualAllServices(privateOnlySaslConns)...),
				PlanOnly: true,
			},
		},
	})
}

// TestIntegration_Cluster_DualListener_OutOfBandFlip pins the fleet-flip
// hazard: connection_type is server-derived on read (cloudv2
// mapper.getConnectionType: any private kafka listener reads back "private")
// and private<->dual is a fleet operation performed outside the public API,
// so a legacy connection_type="public" cluster can start reading back
// "private" under an unchanged config. With RequiresReplace on the attribute,
// surfacing that drift would plan an unprompted cluster destroy; state must
// instead stay pinned to the last user-applied value.
func TestIntegration_Cluster_DualListener_OutOfBandFlip(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-dual-flip"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, awsByocConfig(name), []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("public")),
			}),
			{
				PreConfig: func() {
					if !srv.Cluster.FlipToDualOutOfBand(name) {
						t.Fatal("no stored cluster to flip")
					}
				},
				Config:   awsByocConfig(name),
				PlanOnly: true,
			},
			// Adopting the flipped topology 1:1 into config-managed
			// connections sends nothing (the projected connections already
			// match) but is one corrective apply: the carried connection_type
			// disagrees with the projection, so the plan releases it and the
			// re-read takes the API's value.
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(2)),
					// The API reports a dual cluster as private; adoption must not
					// leave the pre-flip value in state.
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("private")),
				}),
			// From the adopted state, topology changes flow normally and the
			// echo re-plan pass lets connection_type re-derive.
			integration.UpdateLeafStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(publicOnlySaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("connection_type"), knownvalue.StringExact("public")),
					statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("kafka_api").AtMapKey("connections"), knownvalue.ListSizeExact(1)),
				}),
		},
	})
}

// TestIntegration_Cluster_DualListenerConnections_ConfigErrors pins the
// plan-time validators mirroring the control plane's cross-service connections
// rules (cloudv2 dual_mode_connections.go), which are enforced only in server
// code, not buf.validate, and so would otherwise surface as opaque apply
// errors.
func TestIntegration_Cluster_DualListenerConnections_ConfigErrors(t *testing.T) {
	_, factories := clusterSetup(t)

	kafkaOnly := "kafka_api = {\n    " + dualSaslConns + "\n  }"
	steps := []resource.TestStep{
		{
			// connection_type is the legacy topology selector; connections
			// supersede it.
			Config: awsByocConfig("dual-conn-type",
				dualAllServices(dualSaslConns)...),
			ExpectError: regexp.MustCompile(`connection_type cannot be set together with\s+connections`),
		},
		{
			// All three services or none.
			Config:      awsByocNoConnTypeConfig("dual-partial", kafkaOnly),
			ExpectError: regexp.MustCompile(`(?s)must be set on all\s+services`),
		},
		{
			// Topology must match across services.
			Config: awsByocNoConnTypeConfig("dual-topology",
				"kafka_api = {\n    "+dualSaslConns+"\n  }",
				`http_proxy = {
    connections = [{ type = "public", auth = { mode = "sasl" } }]
  }`,
				"schema_registry = {\n    "+dualSaslConns+"\n  }"),
			ExpectError: regexp.MustCompile(`same connection network\s+types`),
		},
		{
			// Duplicate (type, auth) pair.
			Config: awsByocNoConnTypeConfig("dual-dup",
				dualAllServices(`connections = [
      { type = "public", auth = { mode = "sasl" } },
      { type = "public", auth = { mode = "sasl" } },
    ]`)...),
			ExpectError: regexp.MustCompile(`at most one connection entry per \(connection\s+type, auth mode\) pair`),
		},
		{
			// Empty list can never be applied (a cluster on connections must
			// keep at least one; legacy clusters simply omit the attribute).
			Config: awsByocNoConnTypeConfig("dual-empty",
				dualAllServices(`connections = []`)...),
			ExpectError: regexp.MustCompile(`at least 1`),
		},
		{
			// mTLS connection requires the service mtls block with a CA.
			Config: awsByocNoConnTypeConfig("dual-mtls-no-ca",
				`kafka_api = {
    connections = [
      { type = "public",  auth = { mode = "mtls" } },
      { type = "private", auth = { mode = "sasl" } },
    ]
  }`,
				"http_proxy = {\n    "+dualSaslConns+"\n  }",
				"schema_registry = {\n    "+dualSaslConns+"\n  }"),
			ExpectError: regexp.MustCompile(`ca_certificates_pem`),
		},
		{
			// A meaningful mtls block with no mTLS connection has no listener
			// to apply to.
			Config: awsByocNoConnTypeConfig("dual-mtls-orphan",
				`kafka_api = {
    mtls = {
      enabled             = true
      ca_certificates_pem = ["`+testCAPem+`"]
    }
    `+dualSaslConns+`
  }`,
				"http_proxy = {\n    "+dualSaslConns+"\n  }",
				"schema_registry = {\n    "+dualSaslConns+"\n  }"),
			ExpectError: regexp.MustCompile(`no connection uses mTLS\s+auth`),
		},
		{
			// Legacy sasl block cannot coexist with connections.
			Config: awsByocNoConnTypeConfig("dual-sasl-coexist",
				`kafka_api = {
    sasl = { enabled = true }
    `+dualSaslConns+`
  }`,
				"http_proxy = {\n    "+dualSaslConns+"\n  }",
				"schema_registry = {\n    "+dualSaslConns+"\n  }"),
			ExpectError: regexp.MustCompile(`sasl cannot be set together\s+with`),
		},
		{
			// Azure does not support dual listener mode.
			Config: azureDedicatedNoConnTypeConfig("dual-azure",
				dualAllServices(dualSaslConns)...),
			ExpectError: regexp.MustCompile(`supported only on AWS\s+BYOC`),
		},
		{
			// Valid config last: the framework's post-test destroy re-plans
			// the final step's config, and ValidateConfig runs on that path, so
			// an invalid final config would fail the destroy.
			Config:             awsByocNoConnTypeConfig("dual-valid", dualAllServices(dualSaslConns)...),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps:                    steps,
	})
}

// TestIntegration_Cluster_DualListenerConnections_FeatureFlagOff verifies the
// provider surfaces the control plane's PermissionDenied for an org without
// enable-public-private-listeners, rather than masking or retrying it.
func TestIntegration_Cluster_DualListenerConnections_FeatureFlagOff(t *testing.T) {
	srv, factories := clusterSetup(t)
	srv.Cluster.PublicPrivateListenersDisabled = true

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: awsByocNoConnTypeConfig("dual-ff-off",
					dualAllServices(dualSaslConns)...),
				ExpectError: regexp.MustCompile(`not enabled for this\s+organization`),
			},
		},
	})
}

// TestIntegration_Cluster_LegacyMTLS_ImportWithoutBlockPlansClean pins that a
// cluster imported with mTLS enabled, under a config that never had an mtls
// block, is adopted without a removal error: import leaves no marker, so there
// is no removal to report. The import lands on a second address because the
// framework cannot import over an address already in state.
func TestIntegration_Cluster_LegacyMTLS_ImportWithoutBlockPlansClean(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-mtls-import"
	const importedAddr = "redpanda_cluster.imported"
	enabled := tfjsonpath.New("kafka_api").AtMapKey("mtls").AtMapKey("enabled")
	withMTLS := `kafka_api = { mtls = { enabled = true, ca_certificates_pem = ["` + testCAPem + `"] } }`
	withImported := awsDedicatedConfig(name, withMTLS) + fmt.Sprintf(`
resource "redpanda_cluster" "imported" {
  name              = %q
  resource_group_id = redpanda_resource_group.test.id
  network_id        = redpanda_network.test.id
  cloud_provider    = "aws"
  region            = "us-east-1"
  zones             = ["use1-az1"]
  throughput_tier   = "tier-1-aws-v3-arm"
  cluster_type      = "dedicated"
  connection_type   = "public"
  allow_deletion    = true
}
`, name)
	idOfTest := func(s *terraform.State) (string, error) {
		rs, ok := s.RootModule().Resources[clusterAddr]
		if !ok {
			return "", fmt.Errorf("%s not in state", clusterAddr)
		}
		return rs.Primary.ID, nil
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, awsDedicatedConfig(name, withMTLS),
				[]statecheck.StateCheck{statecheck.ExpectKnownValue(clusterAddr, enabled, knownvalue.Bool(true))}),
			{
				ResourceName:       importedAddr,
				ImportState:        true,
				ImportStateIdFunc:  idOfTest,
				ImportStatePersist: true,
				Config:             withImported,
			},
			{
				Config: withImported,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterAddr, plancheck.ResourceActionNoop)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(importedAddr, enabled, knownvalue.Bool(true)),
				},
			},
			// Forget the second address before teardown so the one cluster is
			// deleted once rather than raced by two parallel destroys.
			{
				Config: awsDedicatedConfig(name, withMTLS) + `
removed {
  from = redpanda_cluster.imported
  lifecycle {
    destroy = false
  }
}
`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// TestIntegration_Cluster_LegacyMTLS_OutOfBandEnablePlansClean pins that mTLS
// enabled outside Terraform on a cluster whose config never set the block is
// adopted on refresh without a removal error.
func TestIntegration_Cluster_LegacyMTLS_OutOfBandEnablePlansClean(t *testing.T) {
	srv, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-mtls-oob"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, awsDedicatedConfig(name), nil),
			{
				PreConfig: func() {
					if !srv.Cluster.EnableMTLSOutOfBand(name, testCAPem) {
						t.Fatal("no stored cluster to modify")
					}
				},
				Config:   awsDedicatedConfig(name),
				PlanOnly: true,
			},
		},
	})
}

// TestIntegration_Cluster_ConnectionsManaged_LegacyReturnRejected pins the
// connections-managed marker: a cluster created through connections cannot
// later drop them in favour of connection_type, which would otherwise plan as
// a silent no-op. The marker is stamped on create and read on the next plan.
func TestIntegration_Cluster_ConnectionsManaged_LegacyReturnRejected(t *testing.T) {
	_, factories := clusterSetup(t)

	const name = "tfrp-mock-cl-conn-managed"
	kafkaConns := tfjsonpath.New("kafka_api").AtMapKey("connections")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr,
				awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...),
				[]statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, kafkaConns, knownvalue.ListSizeExact(2)),
				}),
			{
				Config:      awsByocLegacyConfig(name, "public"),
				ExpectError: regexp.MustCompile(`Cluster Managed Through Connections`),
			},
			integration.NoopReapplyStep(clusterAddr, awsByocNoConnTypeConfig(name, dualAllServices(dualSaslConns)...), nil),
		},
	})
}

// Pins that a server-side clear of a presence-less scalar reaches state: the
// control plane empties rpsql_secret_manager_prefix when Redpanda SQL is
// disabled, so the refreshed state must drop the configured value instead of
// carrying it forward and hiding the drift.
func TestIntegration_ClusterGCPBYOVPC_RpsqlDisabledOutOfBandClearsPrefix(t *testing.T) {
	srv, factories := clusterSetup(t)
	const name = "tfrp-mock-cl-rpsql-oob"
	cfg := gcpBYOVPCConfig(gcpBYOVPCOpts{name: name, rpsql: true})
	prefixPath := tfjsonpath.New("customer_managed_resources").AtMapKey("gcp").AtMapKey("rpsql_secret_manager_prefix")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, prefixPath, knownvalue.StringExact("tfrp-rpsql-")),
			}),
			{
				PreConfig: func() {
					if !srv.Cluster.DisableRpsqlOutOfBand(name) {
						t.Fatalf("cluster %s not stored in the fake", name)
					}
				},
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterAddr, "rpsql.enabled", "false"),
					resource.TestCheckNoResourceAttr(clusterAddr, "customer_managed_resources.gcp.rpsql_secret_manager_prefix"),
				),
			},
		},
	})
}

// clusterIDByName returns the fake's id for a stored cluster, for update
// requests a test sends as another client would.
func clusterIDByName(t *testing.T, srv *mock.Server, name string) string {
	t.Helper()
	resp, err := srv.Cluster.ListClusters(context.Background(), &controlplanev1.ListClustersRequest{})
	if err != nil {
		t.Fatalf("ListClusters: %v", err)
	}
	for _, c := range resp.GetClusters() {
		if c.GetName() == name {
			return c.GetId()
		}
	}
	t.Fatalf("cluster %s not stored in the fake", name)
	return ""
}

// Pins that a Connect block the control plane echoes with an empty leaf, the
// shape a leaf-mask clear from another client leaves behind, reads back as
// null on the resource and on the data source.
func TestIntegration_ClusterAWSBYOVPC_ConnectSecurityGroupClearedOutOfBandReadsNull(t *testing.T) {
	srv, factories := clusterSetup(t)
	const name = "tfrp-mock-cl-connect-oob"
	const dsAddr = "data.redpanda_cluster.test"
	cfg := awsBYOVPCConfig(awsBYOVPCOpts{name: name})
	omitted := awsBYOVPCConfig(awsBYOVPCOpts{name: name, omitConnectSG: true}) + `
data "redpanda_cluster" "test" {
  id = redpanda_cluster.test.id
}
`
	sgPath := tfjsonpath.New("customer_managed_resources").AtMapKey("aws").AtMapKey("redpanda_connect_security_group")
	const sgARN = "arn:aws:ec2:us-east-1:123456789012:security-group/sg-rp-connect"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, sgPath.AtMapKey("arn"), knownvalue.StringExact(sgARN)),
			}),
			{
				PreConfig: func() {
					upd := &controlplanev1.ClusterUpdate{}
					upd.SetId(clusterIDByName(t, srv, name))
					cmr := &controlplanev1.CustomerManagedResourcesUpdate{}
					cmr.SetAws(&controlplanev1.CustomerManagedResourcesUpdate_AWS{})
					upd.SetCustomerManagedResources(cmr)
					req := &controlplanev1.UpdateClusterRequest{}
					req.SetCluster(upd)
					req.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"customer_managed_resources.aws.redpanda_connect_security_group.arn"}})
					if _, err := srv.Cluster.UpdateCluster(context.Background(), req); err != nil {
						t.Fatalf("out-of-band clear: %v", err)
					}
				},
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check:              resource.TestCheckNoResourceAttr(clusterAddr, "customer_managed_resources.aws.redpanda_connect_security_group.arn"),
			},
			{
				Config: omitted,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(dsAddr, sgPath, knownvalue.Null()),
				},
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(clusterAddr, plancheck.ResourceActionUpdate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(clusterAddr, sgPath.AtMapKey("arn"), knownvalue.StringExact(sgARN)),
				},
			},
		},
	})
}

// createCapturingID is a CreateStep whose Check records the cluster's ID.
func createCapturingID(cfg string, id *string) resource.TestStep {
	step := integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
		statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
	})
	step.Check = captureClusterID(id)
	return step
}

var (
	deniedCluster = regexp.MustCompile(`denied\s+access\s+to\s+cluster`)
	stateRmAdvice = regexp.MustCompile(`terraform\s+state\s+rm`)
	deleteDenied  = regexp.MustCompile(`denied\s+deleting\s+cluster[\s\S]*still\s+exists[\s\S]*permission\s+to\s+delete`)
)

// TestIntegration_Cluster_DeletedOutOfBand_PermissionDenied removes the cluster
// behind Terraform's back on a server that answers like production, where a
// deleted cluster comes back as PermissionDenied naming the cluster, the same
// answer credentials without access get. Refresh must fail, on plan and on
// destroy alike, and keep the cluster in state; a dropped cluster would let the
// second step pass. Delete itself is not reached here.
func TestIntegration_Cluster_DeletedOutOfBand_PermissionDenied(t *testing.T) {
	srv, factories := clusterSetup(t)

	cfg := awsDedicatedConfig("tfrp-mock-cl-gone-denied")
	var clusterID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			createCapturingID(cfg, &clusterID),
			{
				PreConfig: func() {
					srv.SetDenyMissing(true)
					if _, err := srv.Cluster.DeleteCluster(context.Background(), &controlplanev1.DeleteClusterRequest{Id: clusterID}); err != nil {
						t.Fatalf("PreConfig: delete cluster out of band: %v", err)
					}
				},
				Config:      cfg,
				ExpectError: deniedCluster,
			},
			{
				Config:      cfg,
				Destroy:     true,
				ExpectError: stateRmAdvice,
			},
			{
				// NotFound still drops the cluster, which also lets the
				// TestCase's terminal destroy go through.
				PreConfig: func() { srv.SetDenyMissing(false) },
				Config:    cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(clusterAddr, plancheck.ResourceActionCreate),
					},
				},
			},
		},
	})
}

// TestIntegration_Cluster_DeleteDenied denies the delete of a cluster that
// still reads fine. The destroy must fail with the denial explained, not pass.
func TestIntegration_Cluster_DeleteDenied(t *testing.T) {
	srv, factories := clusterSetup(t)

	cfg := awsDedicatedConfig("tfrp-mock-cl-delete-denied")
	var clusterID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			createCapturingID(cfg, &clusterID),
			{
				PreConfig: func() {
					srv.OverrideOnce(controlplanev1grpc.ClusterService_DeleteCluster_FullMethodName, mock.DeniedOn(clusterID))
				},
				Config:      cfg,
				Destroy:     true,
				ExpectError: deleteDenied,
			},
		},
	})
}

// TestIntegration_Cluster_DestroyWhereMissingIsDenied runs an ordinary destroy
// against a server that answers like production. The cluster the provider just
// deleted starts answering PermissionDenied, and the delete wait must take that
// as done.
func TestIntegration_Cluster_DestroyWhereMissingIsDenied(t *testing.T) {
	srv, factories := clusterSetup(t)
	srv.SetDenyMissing(true)

	cfg := awsDedicatedConfig("tfrp-mock-cl-destroy-denied")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			integration.CreateStep(clusterAddr, cfg, []statecheck.StateCheck{
				statecheck.ExpectKnownValue(clusterAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
			}),
			{Config: cfg, Destroy: true},
		},
	})
}

// TestIntegration_Cluster_ErrorPath_GoneDuringCreate: a NotFound while Create
// waits for the cluster it just created must fail the create and leave the
// cluster in state, tainted, with the configured allow_deletion. Each case is
// what the next apply does with that state.
func TestIntegration_Cluster_ErrorPath_GoneDuringCreate(t *testing.T) {
	const name = "tfrp-mock-cl-gone-in-create"
	deletable := awsDedicatedConfig(name)
	protected := strings.Replace(deletable, "allow_deletion    = true", "allow_deletion    = false", 1)
	if protected == deletable {
		t.Fatal("awsDedicatedConfig no longer sets allow_deletion = true")
	}

	type env struct {
		srv     *mock.Server
		firstID *string
	}
	deleteOutOfBand := func(t *testing.T, e env) {
		t.Helper()
		if _, err := e.srv.Cluster.DeleteCluster(context.Background(), &controlplanev1.DeleteClusterRequest{Id: *e.firstID}); err != nil {
			t.Fatalf("delete cluster out of band: %v", err)
		}
	}
	firstClusterCode := func(e env) codes.Code {
		_, err := e.srv.Cluster.GetCluster(context.Background(), &controlplanev1.GetClusterRequest{Id: *e.firstID})
		return status.Code(err)
	}
	// recreated is the apply that ends every case: a fresh cluster in state
	// and the first one gone from the server.
	recreated := func(e env, action plancheck.ResourceActionType, preConfig func()) resource.TestStep {
		return resource.TestStep{
			PreConfig: preConfig,
			Config:    deletable,
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterAddr, action)},
			},
			Check: func(st *terraform.State) error {
				if id := st.RootModule().Resources[clusterAddr].Primary.ID; id == *e.firstID {
					return fmt.Errorf("cluster %s was not replaced", id)
				}
				if code := firstClusterCode(e); code != codes.NotFound {
					return fmt.Errorf("cluster %s from the failed create is still on the server: %v", *e.firstID, code)
				}
				return nil
			},
		}
	}

	for _, tc := range []struct {
		name   string
		config string
		next   func(t *testing.T, e env) []resource.TestStep
	}{
		{"stale read replaces the cluster", deletable, func(_ *testing.T, e env) []resource.TestStep {
			return []resource.TestStep{recreated(e, plancheck.ResourceActionDestroyBeforeCreate, nil)}
		}},
		{"stale read keeps a cluster that must not be deleted", protected, func(t *testing.T, e env) []resource.TestStep {
			return []resource.TestStep{
				{
					Config:      protected,
					ExpectError: regexp.MustCompile(`cluster deletion not allowed`),
				},
				recreated(e, plancheck.ResourceActionCreate, func() {
					if code := firstClusterCode(e); code != codes.OK {
						t.Fatalf("cluster %s with allow_deletion = false did not survive the refused replace: %v", *e.firstID, code)
					}
					deleteOutOfBand(t, e)
				}),
			}
		}},
		{"really gone, answered NotFound, is created again", deletable, func(t *testing.T, e env) []resource.TestStep {
			return []resource.TestStep{recreated(e, plancheck.ResourceActionCreate, func() { deleteOutOfBand(t, e) })}
		}},
		{"really gone, answered PermissionDenied, fails the plan", deletable, func(t *testing.T, e env) []resource.TestStep {
			return []resource.TestStep{
				{
					PreConfig: func() {
						e.srv.SetDenyMissing(true)
						deleteOutOfBand(t, e)
					},
					Config:      deletable,
					ExpectError: stateRmAdvice,
				},
				recreated(e, plancheck.ResourceActionCreate, func() { e.srv.SetDenyMissing(false) }),
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, factories := clusterSetup(t)
			var firstID string
			e := env{srv: srv, firstID: &firstID}

			steps := []resource.TestStep{{
				PreConfig: func() {
					srv.Cluster.CreateMutator = func(cl *controlplanev1.Cluster) {
						if firstID == "" {
							firstID = cl.GetId()
						}
					}
					srv.OverrideOnce(
						controlplanev1grpc.ClusterService_GetCluster_FullMethodName,
						status.Error(codes.NotFound, "cluster not found"),
					)
				},
				Config:      tc.config,
				ExpectError: regexp.MustCompile(`reported\s+cluster\s+\S+\s+as\s+not\s+found[\s\S]*terraform\s+untaint`),
			}}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories,
				Steps:                    append(steps, tc.next(t, e)...),
			})
		})
	}
}
