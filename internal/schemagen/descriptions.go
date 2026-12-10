// Copyright 2023 Redpanda Data, Inc.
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

package schemagen

import (
	"strings"
)

// commonDescriptions is the shared text for terraform-only fields, one entry
// per field name, used on every resource that declares the field. Yaml
// description overrides were removed; TF-only text lives here, proto-backed
// text comes from apidescriptions.yaml, and provider-behavior exceptions live
// in scopedDescriptions.
var commonDescriptions = map[string]string{
	"allow_deletion":         "Whether Terraform may destroy this resource. Defaults to false; set to true to enable destruction. After `terraform import`, defaults to false — set to true in your config before running `terraform destroy`.",
	"cluster_api_url":        "The cluster API URL. Changing this will prevent deletion of the resource on the existing cluster. It is generally a better idea to delete an existing resource and create a new one than to change this value unless you are planning to do state imports.",
	"cluster_type":           "Cluster type. Type is immutable and can only be set on cluster creation. Can be either byoc or dedicated.",
	"configuration":          "A map of string key/value pairs of topic configurations.",
	"custom_properties_json": "Custom cluster configuration properties in JSON format.",
	"delete_acls":            "Whether to delete the ACLs bound to the role when the role is deleted. Defaults to false.",
	"id":                     "Unique identifier of the resource.",
	"password":               "Password for authentication.",
	"password_wo":            "Password (write-only, not stored in state). Requires Terraform 1.11+. Either password or password_wo must be set.",
	"password_wo_version":    "Version number for password_wo. Increment this value to trigger a password update when using password_wo.",
	"secret_version":         "Version number for client_secret. Increment to trigger a secret update.",
}

// scopedDescriptions carries the few descriptions that can never come from
// apidescriptions.yaml: provider-side behavior (state filtering, Terraform
// plan semantics) and computed-output variants of fields whose shared text
// describes an input. Keyed "<api_schema>.<proto field path>" so one entry
// covers a resource and its datasource. Beats apidesc by design. Entries that
// are genuinely API facts (constraints, enum values, doc links) should move
// upstream into cloudv2 proto comments and be dropped here on a pin bump.
var scopedDescriptions = map[string]string{
	"Cluster.tags":                                     "Tags placed on cloud resources. Keys the control plane manages on its own (`redpanda-*`, `aws-apn-id-*`, `goog-partner-solution`) are kept out of state and cannot be set. A configuration that sets tags owns only the keys it sets: an update adds, changes, and removes the keys in state and leaves the rest of the cluster's tags in place. Import reads every other key into state, so the first apply after it removes the ones the configuration does not set, as the plan shows.",
	"Cluster.api_gateway_access":                       "Whether the cluster's API gateway endpoints (Redpanda Console, the Data Plane API) are exposed publicly or privately: `public` or `private`. Any capitalization is accepted, as is the API's own name for the mode (`NETWORK_ACCESS_MODE_PUBLIC`, `NETWORK_ACCESS_MODE_PRIVATE`), and state keeps the spelling the configuration uses. A cluster created without it gets a private gateway when it has private access and a public one otherwise, and reports that mode by the API's name; removing it from the configuration later leaves the cluster's mode as it is. A private gateway needs a cluster with private access. Redpanda Cloud accepts a mode on a new cluster, and any later change of the mode, only from organizations enabled to set API gateway access, which Redpanda Support turns on by request. A public gateway on a cluster with private access, and any later change of the mode, also need the permission to set API gateway access.",
	"Cluster.cluster_api_url":                          "The URL of the cluster's data plane API.",
	"Cluster.redpanda_version":                         "Redpanda version requested when the cluster is created; when none is requested, Redpanda Cloud picks the latest version available to the organization. `major.minor`, e.g. `26.2`, selects the latest certified install pack of that version. A full install pack version, `major.minor.<14-digit timestamp>`, e.g. `26.2.20261110174043`, pins that exact install pack, and Redpanda Cloud accepts it only from organizations enabled to select install packs directly. The value is sent on create only; `current_redpanda_version` reports the version the cluster runs.",
	"Cluster.nat_gateways":                             "Egress IP addresses of the cluster's NAT gateways, as one comma-separated string. The cluster agent re-samples them on its own schedule, so the value can change between reads, is refreshed on every plan, and shows as known after apply in any update plan.",
	"Cluster.cloud_storage.skip_destroy":               "If true, cloud storage is not deleted when the cluster is destroyed.",
	"Cluster.cloud_storage.azure.container_name":       "Name of the Azure storage container.",
	"Cluster.cloud_storage.azure.storage_account_name": "Name of the Azure storage account.",
	"Cluster.cloud_storage.gcp.name":                   "Name of the GCP storage bucket.",
	"Cluster.customer_managed_resources.gcp.redpanda_connect_service_account":             "Service account for the Redpanda Connect workload.",
	"Cluster.customer_managed_resources.gcp.redpanda_connect_api_service_account":         "Service account for the Redpanda Connect API.",
	"Cluster.customer_managed_resources.gcp.redpanda_operator_service_account":            "Service account for the Redpanda operator, which secrets in cluster properties need.",
	"Cluster.customer_managed_resources.aws.redpanda_connect_node_group_instance_profile": "Instance profile of the node group for Redpanda Connect.",
	"Cluster.customer_managed_resources.aws.redpanda_connect_security_group":              "Security group for Redpanda Connect.",
	"CloudProviderAccess.name":                    "Human-readable name for this cloud provider access. Unique within the organization.",
	"CloudProviderAccess.cloud_provider":          "Cloud provider type. Only `aws` is supported.",
	"CloudProviderAccess.aws":                     "AWS cross-account access configuration, used when `cloud_provider` is `aws`.",
	"CloudProviderAccess.aws.role_arn":            "Full ARN of the IAM role Redpanda assumes in your AWS account, in the commercial `aws` partition. The role's trust policy must allow the principal and external ID returned by the `redpanda_cloud_provider_access_prerequisites` data source.",
	"CloudProviderAccess.aws.external_id":         "External ID for STS AssumeRole confused deputy protection, set by the server to the organization ID. Include it in the IAM role trust policy's `sts:ExternalId` condition.",
	"CloudProviderAccess.state":                   "Current state of the cloud provider access.",
	"Network.cloud_provider_access_id":            "ID of the `redpanda_cloud_provider_access` Redpanda uses to provision the network in your AWS account. Requires `cluster_type` `byoc` and `cloud_provider` `aws`, and conflicts with `customer_managed_resources`. Redpanda provisions and destroys the BYOC agent for clusters on this network, so no local cloud credentials are needed. Changing it to another cloud provider access for the same AWS account updates the network in place; the API refuses to add one to an existing network or remove it.",
	"Network.state":                               "Current state of the network.",
	"ServerlessCluster.console_url":               "Public Console URL for the serverless cluster.",
	"ServerlessCluster.console_private_url":       "Private Console URL for the serverless cluster.",
	"CreateTopicRequest.Topic.partition_count":    "The number of partitions for the topic. Increases are fully supported without data loss.",
	"CreateUserRequest.User.mechanism":            "Which authentication method to use. See https://docs.redpanda.com/current/manage/security/authentication/ for more information.",
	"Pipeline.state":                              "Desired state of the pipeline: 'running' or 'stopped'. When omitted, a new pipeline is created stopped and later applies leave it in whatever state it is in, restarting a running pipeline after a config change. 'stopped' means the stop was requested: the dataplane reports a pipeline stopped before its workload has finished shutting down.",
	"ServerlessCluster.cluster_api_url":           "The URL of the dataplane API for the serverless cluster.",
	"ServerlessCluster.private_link_id":           "Private link ID for the serverless cluster. Must be set if private networking is enabled.",
	"ServerlessCluster.networking_config.private": "Private network state. Valid values: STATE_UNSPECIFIED, STATE_DISABLED, STATE_ENABLED.",
	"ServerlessCluster.networking_config.public":  "Public network state. Valid values: STATE_UNSPECIFIED, STATE_DISABLED, STATE_ENABLED.",
	"ServerlessPrivateLink.aws_config":            "AWS-specific configuration. Required when cloud_provider is `aws`.",
}

// resourceScopedDescriptions overlays scopedDescriptions on the resource
// schema only: text about configuring an attribute, which the data source
// reads but cannot set. Same keys as scopedDescriptions.
var resourceScopedDescriptions = map[string]string{
	"Cluster.customer_managed_resources.gcp.redpanda_connect_service_account":             "Service account for the Redpanda Connect workload. Set together with `redpanda_connect_api_service_account`; the control plane turns Redpanda Connect on only when both are set. Removing both accounts from the configuration clears them on the cluster and turns Redpanda Connect off; removing one alone is refused at plan.",
	"Cluster.customer_managed_resources.gcp.redpanda_connect_api_service_account":         "Service account for the Redpanda Connect API. Set together with `redpanda_connect_service_account`; the control plane turns Redpanda Connect on only when both are set. Removing both accounts from the configuration clears them on the cluster and turns Redpanda Connect off; removing one alone is refused at plan.",
	"Cluster.customer_managed_resources.gcp.redpanda_operator_service_account":            "Service account for the Redpanda operator, which secrets in cluster properties need. Removing it from the configuration clears it on the cluster.",
	"Cluster.customer_managed_resources.aws.redpanda_connect_node_group_instance_profile": "Instance profile of the node group for Redpanda Connect. Set together with `redpanda_connect_security_group`; the control plane turns Redpanda Connect on only when both are set. Removing both blocks from the configuration clears them on the cluster and turns Redpanda Connect off; removing one alone is refused at plan.",
	"Cluster.customer_managed_resources.aws.redpanda_connect_security_group":              "Security group for Redpanda Connect. Set together with `redpanda_connect_node_group_instance_profile`; the control plane turns Redpanda Connect on only when both are set. Removing both blocks from the configuration clears them on the cluster and turns Redpanda Connect off; removing one alone is refused at plan.",
}

// curatedDescription resolves a synthetic/extra attribute's description:
// scoped entry first (provider-behavior exceptions), then the shared
// plain-name table / mechanical default via generateDescription.
func curatedDescription(scope, path, name, attrType string) string {
	if scope != "" {
		if desc, ok := scopedDescriptions[scope+"."+path]; ok {
			return desc
		}
	}
	return generateDescription(name, "", attrType)
}

var abbreviations = map[string]string{
	"id": "ID", "url": "URL", "uri": "URI", "api": "API",
	"http": "HTTP", "json": "JSON", "xml": "XML", "sql": "SQL",
	"ssh": "SSH", "tls": "TLS", "ssl": "SSL", "aws": "AWS",
	"gcp": "GCP", "vpc": "VPC", "dns": "DNS", "arn": "ARN",
	"mtls": "mTLS", "sasl": "SASL", "psc": "PSC", "nat": "NAT",
	"aks": "AKS", "gke": "GKE", "k8s": "Kubernetes",
	"ipv4": "IPv4", "cidr": "CIDR",
}

func generateDescription(name, parentPath, attrType string) string {
	if desc, ok := commonDescriptions[name]; ok && parentPath == "" {
		return desc
	}

	parent := humanize(parentPath)

	switch {
	case name == "id" && parentPath == "":
		return "ID of the resource"
	case name == "id":
		return parent + " ID"
	case strings.HasSuffix(name, "_id"):
		return humanize(name)
	case name == "enabled":
		return "Whether " + parent + " is enabled"
	case name == "url":
		return parent + " URL"
	case strings.HasSuffix(name, "_url"):
		return humanize(name)
	case name == "name" && parent != "":
		return "Name of the " + lowFirst(parent)
	case name == "name":
		return "Name"
	case strings.HasSuffix(name, "_name"):
		return humanize(name)
	case name == "arn":
		return "ARN for the " + lowFirst(parent)
	case name == "email":
		return "Email address for the " + lowFirst(parent)
	case name == "created_at":
		return "Timestamp of when the " + lowFirst(parent) + " was created"
	case name == "updated_at":
		return "Timestamp of when the " + lowFirst(parent) + " was last updated"
	case name == "deleted_at":
		return "Timestamp of when the " + lowFirst(parent) + " was deleted"
	case strings.HasSuffix(name, "_at"):
		return humanize(name)
	default:
		// no name-pattern match, so try AttrType-specific defaults below
	}

	switch attrType {
	case AttrTypeSingleNested:
		return humanize(name) + " configuration"
	case AttrTypeListNested:
		return "List of " + lowFirst(humanize(name))
	case AttrTypeList:
		return humanize(name)
	case AttrTypeMap, AttrTypeMapNested:
		return humanize(name)
	case AttrTypeBool:
		return "Whether " + lowFirst(humanize(name)) + " is enabled"
	default:
		// no AttrType-specific description, so fall through to generic humanize(name)
	}

	return humanize(name)
}

func humanize(s string) string {
	if s == "" {
		return ""
	}

	if i := strings.LastIndex(s, "."); i >= 0 {
		s = s[i+1:]
	}
	parts := strings.Split(s, "_")
	for i, p := range parts {
		if abbr, ok := abbreviations[strings.ToLower(p)]; ok {
			parts[i] = abbr
		} else if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func lowFirst(s string) string {
	if s == "" {
		return s
	}

	firstWord := strings.SplitN(s, " ", 2)[0]
	for _, abbr := range abbreviations {
		if firstWord == abbr {
			return s
		}
	}
	return strings.ToLower(s[:1]) + s[1:]
}
