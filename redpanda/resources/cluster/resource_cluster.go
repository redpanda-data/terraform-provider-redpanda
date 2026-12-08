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

// Package cluster contains the implementation of the Cluster resource
// following the Terraform framework interfaces.
package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	controlplanev1 "buf.build/gen/go/redpandadata/cloud/protocolbuffers/go/redpanda/api/controlplane/v1"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/redpanda-data/terraform-provider-redpanda/internal/clustermask"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/base"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/config"
	clustermodel "github.com/redpanda-data/terraform-provider-redpanda/redpanda/models/cluster"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/utils"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/utils/enums"
)

var (
	_ resource.Resource                = &Cluster{}
	_ resource.ResourceWithConfigure   = &Cluster{}
	_ resource.ResourceWithImportState = &Cluster{}
	_ resource.ResourceWithModifyPlan  = &Cluster{}
)

// Cluster represents a cluster managed resource
type Cluster struct {
	base.ResourceBase
	Byoc utils.ByocRunner
}

// NewCluster constructs a Cluster resource.
func NewCluster() *Cluster {
	c := &Cluster{}
	c.ResourceBase = base.NewResourceBase(
		"redpanda_cluster",
		ResourceClusterSchema,
		func(p config.Resource) { c.Byoc = p.ByocClient },
	)
	return c
}

// byocPreflight runs the byoc runner's cloud-config check for a BYOC cluster
// so a provider missing what the plugin needs fails before the control plane
// is asked to create or delete anything. An unknown cloud provider is left to
// the apply-time call.
func (c *Cluster) byocPreflight(ctx context.Context, clusterType, cloudProvider types.String) diag.Diagnostics {
	var diags diag.Diagnostics
	if clusterType.ValueString() != enums.ClusterTypeToString(controlplanev1.Cluster_TYPE_BYOC) || cloudProvider.IsUnknown() || cloudProvider.IsNull() {
		return diags
	}
	checker, ok := c.Byoc.(utils.ByocCloudConfigChecker)
	if !ok {
		return diags
	}
	if err := checker.CheckCloudConfig(ctx, cloudProvider.ValueString()); err != nil {
		diags.AddError("Provider is missing the cloud configuration the byoc plugin needs", err.Error())
	}
	return diags
}

// clusterEnvelope returns the cluster's type and cloud provider as the
// schema's string forms.
func clusterEnvelope(cl *controlplanev1.Cluster) (clusterType, cloudProvider types.String) {
	return types.StringValue(enums.ClusterTypeToString(cl.GetType())), types.StringValue(enums.CloudProviderToString(cl.GetCloudProvider()))
}

// Create creates a new Cluster resource. It updates the state if the resource is successfully created
func (c *Cluster) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan clustermodel.ResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// ModifyPlan ran this at plan time, but a saved plan can be applied
	// from another environment.
	resp.Diagnostics.Append(c.byocPreflight(ctx, plan.ClusterType, plan.CloudProvider)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createReq, expandDiags := clustermodel.ExpandCreate(ctx, &plan)
	resp.Diagnostics.Append(expandDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	clResp, err := c.CpCl.Cluster.CreateCluster(ctx, createReq)
	if err != nil {
		resp.Diagnostics.AddError("failed to create cluster", utils.DeserializeGrpcError(err))
		return
	}
	op := clResp.Operation
	clusterID := op.GetResourceId()
	tflog.Info(ctx, "creating cluster", map[string]any{"cluster_id": clusterID})

	createTimeout, diags := plan.Timeouts.Create(ctx, 90*time.Minute)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var ranByoc, agentOwnerDecided, redpandaManagedAgent bool
	cl, err := utils.RetryGetCluster(ctx, createTimeout, clusterID, c.CpCl, func(cl *controlplanev1.Cluster) *utils.RetryError {
		switch cl.GetState() {
		case controlplanev1.Cluster_STATE_CREATING:
			return utils.RetryableError(fmt.Errorf("expected cluster to be ready but was in state %v%s", cl.GetState(), stateDescriptionSuffix(cl)))
		case controlplanev1.Cluster_STATE_CREATING_AGENT:
			if cl.Type == controlplanev1.Cluster_TYPE_BYOC && !agentOwnerDecided {
				// Decided here rather than before CreateCluster, so a cluster
				// that cannot be on a cloud provider access network never
				// reads the network during Create, and decided once, so a
				// retried byoc apply does not read it again.
				if utils.ByocAgentCanBeRedpandaManaged(cl.GetType(), cl.GetCloudProvider()) {
					managed, err := utils.NetworkUsesCloudProviderAccess(ctx, c.CpCl, cl.GetNetworkId())
					if err != nil {
						wrapped := fmt.Errorf("failed to read network %s: %w", cl.GetNetworkId(), err)
						if utils.IsTransientServerError(err) {
							return utils.RetryableError(wrapped)
						}
						return utils.NonRetryableError(wrapped)
					}
					resp.Diagnostics.Append(stampAgentManaged(ctx, managed, resp.Private)...)
					if managed {
						tflog.Info(ctx, "Redpanda manages the BYOC agent for this cluster's network; no local byoc run", map[string]any{"cluster_id": clusterID})
					}
					redpandaManagedAgent = managed
				}
				agentOwnerDecided = true
			}
			if cl.Type == controlplanev1.Cluster_TYPE_BYOC && !redpandaManagedAgent && !ranByoc {
				if rerr := c.runByoc(ctx, clusterID, "apply"); rerr != nil {
					return rerr
				}
				ranByoc = true
			}
			return utils.RetryableError(fmt.Errorf("expected cluster to be ready but was in state %v%s", cl.GetState(), stateDescriptionSuffix(cl)))
		case controlplanev1.Cluster_STATE_READY:
			return nil
		case controlplanev1.Cluster_STATE_FAILED:
			return utils.NonRetryableError(fmt.Errorf("expected cluster to be ready but was in state %v%s", cl.GetState(), stateDescriptionSuffix(cl)))
		case controlplanev1.Cluster_STATE_DELETING, controlplanev1.Cluster_STATE_DELETING_AGENT:
			return utils.NonRetryableError(fmt.Errorf("cluster is being deleted (state %v), cannot complete creation", cl.GetState()))
		default:
			return utils.NonRetryableError(fmt.Errorf("unhandled state %v. please report this issue to the provider developers", cl.GetState()))
		}
	})
	if err != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, clustermodel.GenerateMinimalResourceModel(types.StringValue(clusterID), plan.Timeouts))...)
		resp.Diagnostics.AddError(fmt.Sprintf("failed to create cluster with ID %q", clusterID), utils.DeserializeGrpcError(err))
		return
	}

	if cl == nil {
		// CreateCluster succeeded, so the ID stays in state: a NotFound from
		// a stale read must not lose a live cluster, nor the agent
		// infrastructure a byoc apply provisioned for it.
		// The minimal model allows deletion, and Delete goes by state, so
		// without the planned value the replace of this tainted cluster
		// would delete one configured with allow_deletion = false.
		notFound := clustermodel.GenerateMinimalResourceModel(types.StringValue(clusterID), plan.Timeouts)
		notFound.AllowDeletion = plan.AllowDeletion
		resp.Diagnostics.Append(resp.State.Set(ctx, notFound)...)
		resp.Diagnostics.AddError(
			fmt.Sprintf("cluster %s was not found while waiting for it to be created", clusterID),
			fmt.Sprintf("Redpanda Cloud reported cluster %s as not found while the provider was waiting for it to be created. "+
				"The create request had succeeded, so the cluster is kept in Terraform state, marked tainted.\n\n"+
				"The next plan reads the cluster again. If it exists, the plan replaces it, which deletes it first. "+
				"Where allow_deletion is false that delete is refused, and changing allow_deletion has no effect while the cluster is tainted. "+
				"To keep the cluster, run `terraform untaint <resource address>`; `terraform state list` shows the address.\n\n"+
				"If the cluster is gone, the plan either drops it from state and creates it again, or fails with a PermissionDenied error that says how to remove it from state, "+
				"depending on how Redpanda Cloud answers for a missing cluster.", clusterID),
		)
		return
	}
	state, flatDiags := clustermodel.Flatten(ctx, cl, &plan)
	resp.Diagnostics.Append(flatDiags...)
	if resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, clustermodel.GenerateMinimalResourceModel(types.StringValue(clusterID), plan.Timeouts))...)
		resp.Diagnostics.AddError("failed to generate model for state during cluster.Create", "")
		return
	}
	state.KeepConfiguredSpellings(&plan)
	state.Tags = clustermodel.RetainConfiguredTags(state.Tags, stampConfiguredTags(ctx, req.Config, resp.Private, resp.Private, &resp.Diagnostics))
	tflog.Info(ctx, "cluster created", map[string]any{"cluster_id": clusterID})
	// ModifyPlan is skipped on create, so the connections-managed marker
	// is stamped here.
	if configManagesConnections(ctx, req.Config, &resp.Diagnostics) {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, connectionsManagedKey, []byte(`true`))...)
	}
	stampMTLSConfigured(ctx, req.Config, resp.Private, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Read reads Cluster resource's values and updates the state.
func (c *Cluster) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var model clustermodel.ResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &model)...)

	cl, err := c.CpCl.ClusterForID(ctx, model.ID.ValueString())
	if err != nil {
		if utils.ControlPlaneNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(utils.ControlPlaneResourceError(fmt.Sprintf("failed to read cluster %s", model.ID), "cluster", model.ID.ValueString(), err))
		return
	}

	logPrivateLinkResponse(ctx, cl)
	tflog.Debug(ctx, "read cluster", map[string]any{"cluster_id": cl.GetId(), "state": cl.GetState().String()})

	if cl.GetState() == controlplanev1.Cluster_STATE_DELETING || cl.GetState() == controlplanev1.Cluster_STATE_DELETING_AGENT {
		resp.Diagnostics.Append(resp.State.Set(ctx, clustermodel.GenerateMinimalResourceModel(types.StringValue(cl.GetId()), model.Timeouts))...)
		resp.Diagnostics.AddWarning(fmt.Sprintf("cluster %s is in state %s", model.ID.ValueString(), cl.GetState()), "")
		return
	}

	state, flatDiags := clustermodel.Flatten(ctx, cl, &model)
	resp.Diagnostics.Append(flatDiags...)
	if resp.Diagnostics.HasError() {
		resp.Diagnostics.AddError("failed to generate model for state during cluster.Read", "")
		return
	}
	state.KeepConfiguredSpellings(&model)
	state.Tags = clustermodel.RetainConfiguredTags(state.Tags, configuredTagKeys(ctx, req.Private, &resp.Diagnostics))
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	resp.Diagnostics.Append(c.recordAgentManagedIfMissing(ctx, cl, req.Private, resp.Private)...)
}

// agentManagedReader is the part of framework private state the key is read
// from.
type agentManagedReader interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

// recordAgentManagedIfMissing records who runs an AWS BYOC cluster's agent
// when state lacks it, as for state an older provider wrote or a cluster
// imported, with one network read. A recorded value is kept: it cannot change
// while the cluster lives. A failed read leaves the key unset for Delete to
// resolve rather than failing refresh.
func (c *Cluster) recordAgentManagedIfMissing(ctx context.Context, cl *controlplanev1.Cluster, r agentManagedReader, w agentManagedWriter) diag.Diagnostics {
	if !utils.ByocAgentCanBeRedpandaManaged(cl.GetType(), cl.GetCloudProvider()) {
		return nil
	}
	if marker, d := r.GetKey(ctx, agentManagedKey); !d.HasError() && len(marker) > 0 {
		return nil
	}
	managed, err := utils.NetworkUsesCloudProviderAccess(ctx, c.CpCl, cl.GetNetworkId())
	if err != nil {
		tflog.Warn(ctx, "could not record who runs the BYOC agent; Delete will read the network", map[string]any{"cluster_id": cl.GetId(), "error": err.Error()})
		return nil
	}
	return stampAgentManaged(ctx, managed, w)
}

// Update a Redpanda cluster
func (c *Cluster) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan clustermodel.ResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state clustermodel.ResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "updating cluster", map[string]any{"cluster_id": plan.ID.ValueString()})

	diffedPayload, mask, expandDiags := clustermodel.ExpandUpdateWithMask(ctx, &plan, &state)
	resp.Diagnostics.Append(expandDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// customer_managed_resources is accepted only at specific leaf paths, and only
	// for the changed control-plane-updatable leaves; expand the bare top-level
	// entry the diff emits into those (see internal/clustermask).
	statePayload, stateDiags := clustermodel.ExpandUpdate(ctx, &state)
	resp.Diagnostics.Append(stateDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	clustermask.ExpandCustomerManagedResourceLeaves(mask, diffedPayload.GetCustomerManagedResources(), statePayload.GetCustomerManagedResources())
	// The public-API mapper accepts rpsql and kafka_connect only at leaf
	// granularity, not the top-level path the diff emits, so expand those before
	// the request (see internal/clustermask).
	clustermask.ExpandLeafPaths(mask)
	// Dual listener mode. connections[] is ALWAYS projected on read, so the
	// plan echoes it even when the user never configured it; sending that echo
	// under a mask would silently adopt dual listener mode on a legacy cluster.
	// Only the CONFIG says whether the user manages connections: strip the echo
	// for services whose config leaves connections null.
	stripEchoedConnections(ctx, req.Config, diffedPayload, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// A service updated through connections must then be masked at leaf
	// granularity or the control plane rejects the request over the
	// always-projected sasl block (see clustermask.ExpandConnectionLeaves).
	clustermask.ExpandConnectionLeaves(mask, map[string]bool{
		"kafka_api":       len(diffedPayload.GetKafkaApi().GetConnections()) > 0,
		"http_proxy":      len(diffedPayload.GetHttpProxy().GetConnections()) > 0,
		"schema_registry": len(diffedPayload.GetSchemaRegistry().GetConnections()) > 0,
	})
	// The control plane replaces cloud_provider_tags under the mask, so the
	// payload must carry the keys this configuration does not own or the
	// update would remove them without the plan ever showing it.
	if slices.Contains(mask.GetPaths(), "cloud_provider_tags") {
		current, err := c.CpCl.ClusterForID(ctx, plan.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(fmt.Sprintf("failed to read cluster %s", plan.ID), utils.DeserializeGrpcError(err))
			return
		}
		diffedPayload.CloudProviderTags = clustermodel.MergeConfiguredTags(current.GetCloudProviderTags(), state.Tags, plan.Tags)
	}
	diffedPayload.Id = plan.ID.ValueString()
	updateReq := &controlplanev1.UpdateClusterRequest{
		Cluster:    diffedPayload,
		UpdateMask: mask,
	}

	if len(updateReq.UpdateMask.Paths) != 0 {
		op, err := c.CpCl.Cluster.UpdateCluster(ctx, updateReq)
		if err != nil {
			resp.Diagnostics.AddError("failed to send cluster update request", utils.DeserializeGrpcError(err))
			return
		}
		updateTimeout, diags := plan.Timeouts.Update(ctx, 180*time.Minute)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
		if err := utils.AreWeDoneYet(ctx, op.GetOperation(), updateTimeout, c.CpCl.Operation); err != nil {
			resp.Diagnostics.AddError("failed while waiting to update cluster", utils.DeserializeGrpcError(err))
			return
		}
	}

	cl, err := c.CpCl.ClusterForID(ctx, plan.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("failed to read cluster %s", plan.ID), utils.DeserializeGrpcError(err))
		return
	}

	newState, flatDiags := clustermodel.Flatten(ctx, cl, &plan)
	resp.Diagnostics.Append(flatDiags...)
	if resp.Diagnostics.HasError() {
		resp.Diagnostics.AddError("failed to generate model for state during cluster.Update", "")
		return
	}
	newState.KeepConfiguredSpellings(&plan)
	newState.Tags = clustermodel.RetainConfiguredTags(newState.Tags, stampConfiguredTags(ctx, req.Config, req.Private, resp.Private, &resp.Diagnostics))
	tflog.Info(ctx, "cluster updated", map[string]any{"cluster_id": plan.ID.ValueString()})
	resp.Diagnostics.Append(resp.State.Set(ctx, newState)...)
}

// Delete deletes the Cluster resource.
func (c *Cluster) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var model clustermodel.ResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &model)...)

	if !model.AllowDeletion.ValueBool() {
		resp.Diagnostics.AddError("cluster deletion not allowed", "allow_deletion is set to false")
		return
	}

	clusterID := model.ID.ValueString()
	tflog.Info(ctx, "deleting cluster", map[string]any{"cluster_id": clusterID})
	cl, err := c.CpCl.ClusterForID(ctx, clusterID)
	if err != nil {
		if utils.ControlPlaneNotFound(err) {
			return
		}
		resp.Diagnostics.Append(utils.ControlPlaneResourceError(fmt.Sprintf("failed to read cluster %s", model.ID), "cluster", clusterID, err))
		return
	}
	// The control plane's type and cloud provider are present even in the
	// minimal state a failed create leaves behind when no refresh ran.
	envelopeType, envelopeProvider := clusterEnvelope(cl)
	resp.Diagnostics.Append(c.byocPreflight(ctx, envelopeType, envelopeProvider)...)
	if resp.Diagnostics.HasError() {
		return
	}

	marker, d := req.Private.GetKey(ctx, agentManagedKey)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	redpandaManagedAgent, parseErr := strconv.ParseBool(string(marker))
	if parseErr != nil {
		var diags diag.Diagnostics
		redpandaManagedAgent, diags = c.redpandaManagesAgent(ctx, cl.GetType(), cl.GetCloudProvider(), cl.GetNetworkId())
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	if cl.GetState() != controlplanev1.Cluster_STATE_DELETING && cl.GetState() != controlplanev1.Cluster_STATE_DELETING_AGENT {
		delReq, _ := clustermodel.ExpandDelete(ctx, &model)
		if _, err := c.CpCl.Cluster.DeleteCluster(ctx, delReq); err != nil {
			resp.Diagnostics.Append(utils.ControlPlaneDeleteDeniedError("failed to delete cluster", "cluster", clusterID, err))
			return
		}
	}

	deleteTimeout, diags := model.Timeouts.Delete(ctx, 90*time.Minute)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ranByoc := false
	_, err = utils.RetryGetClusterUntilDeleted(ctx, deleteTimeout, clusterID, c.CpCl, func(cl *controlplanev1.Cluster) *utils.RetryError {
		if cl.GetState() == controlplanev1.Cluster_STATE_DELETING {
			return utils.RetryableError(fmt.Errorf("expected cluster to be deleted but was in state %v", cl.GetState()))
		}
		if cl.GetState() == controlplanev1.Cluster_STATE_DELETING_AGENT {
			if cl.Type == controlplanev1.Cluster_TYPE_BYOC && !redpandaManagedAgent && !ranByoc {
				if rerr := c.runByoc(ctx, clusterID, "destroy"); rerr != nil {
					return rerr
				}
				ranByoc = true
			}
			return utils.RetryableError(fmt.Errorf("expected cluster to be deleted but was in state %v", cl.GetState()))
		}
		return utils.NonRetryableError(fmt.Errorf("unhandled state %v. please report this issue to the provider developers", cl.GetState()))
	})
	if err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("failed to delete cluster %s", model.ID), utils.DeserializeGrpcError(err))
		return
	}
	tflog.Info(ctx, "cluster deleted", map[string]any{"cluster_id": clusterID})
}

// agentManagedKey records, in framework private state, whether the control
// plane runs an AWS BYOC cluster's agent ("true") or the provider runs the
// byoc plugin ("false"). The answer is fixed for the cluster's life: the API
// lets a network neither gain nor lose a cloud provider access, and
// network_id forces replacement. Create stamps it if it observes the cluster
// in CREATING_AGENT, Read fills it in once for state that still lacks it, and
// Delete uses it, reading the network only when neither managed to. Clusters that cannot be on such a network never get the key
// and never read the network. A migration of existing networks onto an
// access would need Read to re-derive it.
const agentManagedKey = "byoc_agent_managed"

// redpandaManagesAgent resolves who runs the agent of a cluster of type t on
// cloud provider cp, surfacing a failed network read as a diagnostic.
func (c *Cluster) redpandaManagesAgent(ctx context.Context, t controlplanev1.Cluster_Type, cp controlplanev1.CloudProvider, networkID string) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	managed, err := utils.ByocAgentManagedByRedpanda(ctx, c.CpCl, t, cp, networkID)
	if err != nil {
		diags.AddError(fmt.Sprintf("failed to read network %s", networkID), utils.DeserializeGrpcError(err))
		return false, diags
	}
	if managed {
		tflog.Info(ctx, "Redpanda manages the BYOC agent for this cluster's network; no local byoc run", map[string]any{"network_id": networkID})
	}
	return managed, diags
}

// agentManagedWriter is the part of framework private state the key is set on.
type agentManagedWriter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// stampAgentManaged records who runs the cluster's agent in private state.
func stampAgentManaged(ctx context.Context, managed bool, w agentManagedWriter) diag.Diagnostics {
	return w.SetKey(ctx, agentManagedKey, []byte(strconv.FormatBool(managed)))
}

// runByoc runs the rpk byoc verb for the cluster's agent, classifying the
// failure for the retry loop.
func (c *Cluster) runByoc(ctx context.Context, clusterID, verb string) *utils.RetryError {
	if err := c.Byoc.RunByoc(ctx, clusterID, verb, nil); err != nil {
		if utils.IsRetryableByocError(err) {
			tflog.Debug(ctx, fmt.Sprintf("Retryable byoc error during %s: %v", verb, err))
			return utils.RetryableError(err)
		}
		return utils.NonRetryableError(err)
	}
	return nil
}

// ImportState imports and update the state of the cluster resource.
func (*Cluster) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	resp.Diagnostics.Append(utils.ImportStateBoolFromSchemaDefault(ctx, ResourceClusterSchema(ctx), &resp.State, "allow_deletion")...)
}

// networkHasCMR reports whether the network has customer-managed resources.
// A transient failure is retried for networkReadBudget; any failure left after
// that is returned, so the plan guard that needs the answer fails closed.
func (c *Cluster) networkHasCMR(ctx context.Context, id string) (bool, error) {
	if c.CpCl == nil {
		return false, errors.New("provider is not configured")
	}
	nw, err := utils.NetworkForIDRetrying(ctx, c.CpCl, id, networkReadBudget)
	if err != nil {
		return false, err
	}
	return nw.GetCustomerManagedResources() != nil, nil
}

// networkReadBudget bounds the retries of a network read made at plan time,
// which must not stall on an outage the apply path rides out.
const networkReadBudget = 30 * time.Second

// ModifyPlan runs the customer-managed resources guards on both branches: on
// an update plan the rules the control plane checks too late or not at all
// (plan_modifiers_cmr.go), and on a create plan, plain or the create pass of
// a replace, the ones that need no prior state.
//
// It marks endpoint and private-link.status objects Unknown when
// private-link config changes, so populated→null transitions don't trip
// "inconsistent result after apply" (terraform-plugin-framework#1211).
// Pairs with the parent objectplanmodifier.UseNonNullStateForUnknown
// migration in schema_resource.go: that handles null→populated; this
// handles populated→null.
//
// It also runs the byoc preflight on create and destroy plans, the plans the
// rest of the method does not touch, so a provider missing what the plugin
// needs fails at plan. Update and no-change plans never run the plugin and
// are left alone, so a workstation holding only Redpanda credentials can
// still plan against an existing BYOC cluster.
func (c *Cluster) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if create, destroy := req.State.Raw.IsNull(), req.Plan.Raw.IsNull(); create || destroy {
		if create && !destroy && !runPlanGuards(ctx, req, resp,
			guardReplaceWithStateOnlySettings, guardRpsqlCMRWhileDisabled, guardConnectPairing) {
			return
		}
		getAttr := req.Plan.GetAttribute
		if destroy {
			getAttr = req.State.GetAttribute
		}
		var clusterType, cloudProvider, id types.String
		resp.Diagnostics.Append(getAttr(ctx, path.Root("cluster_type"), &clusterType)...)
		resp.Diagnostics.Append(getAttr(ctx, path.Root("cloud_provider"), &cloudProvider)...)
		resp.Diagnostics.Append(getAttr(ctx, path.Root("id"), &id)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if destroy && (clusterType.IsNull() || cloudProvider.IsNull()) && c.CpCl != nil {
			// A failed create leaves a state with only the id, and a destroy
			// planned without a refresh keeps it that way; the control plane
			// still knows the cluster. A lookup failure is left to Delete.
			cl, err := c.CpCl.ClusterForID(ctx, id.ValueString())
			if err == nil {
				clusterType, cloudProvider = clusterEnvelope(cl)
			} else if !utils.ControlPlaneNotFound(err) {
				tflog.Warn(ctx, "byoc preflight skipped at plan: cluster lookup failed", map[string]any{"cluster_id": id.ValueString(), "error": err.Error()})
			}
		}
		resp.Diagnostics.Append(c.byocPreflight(ctx, clusterType, cloudProvider)...)
		return
	}
	keepGatewaySpelling(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	guardTransition := func(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
		guardCustomerManagedResourcesTransition(ctx, req, resp, c.networkHasCMR)
	}
	if !runPlanGuards(ctx, req, resp, recordStateOnlySettings, guardRpsqlCMRWhileDisabled, guardConnectPairing, guardOperatorAccountRemoved, guardTransition) {
		return
	}
	// Reject the dual->legacy attempt before any plan surgery, and keep the
	// connections-managed marker current.
	guardConnectionsManaged(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	// Reject adding public listeners to a private-only cluster, the one
	// topology transition the control plane cannot perform in place.
	guardPrivateOnlyGainsPublic(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	// A removed mtls block plans as no change; reject it rather than leave
	// mTLS on silently.
	guardLegacyMTLSRemoval(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	// connections[] is a projection of the service's listeners, so a legacy
	// sasl/mtls change re-derives it server-side (e.g. enabling mtls adds an
	// mTLS entry). The plan carries the prior echo when the user doesn't
	// manage connections; mark it unknown so the new projection can land.
	markConnectionsUnknownOnLegacyListenerChange(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	// Mirror image: config-managed connections changes re-derive the sasl
	// echoes and connection_type server-side; mark them unknown so the new
	// projection can land.
	markEchoesUnknownOnConnectionsChange(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	markPrivateLinkDerivedUnknownOnChange(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	pinNatGatewaysOnNoOpPlan(ctx, req, resp)
}

// markPrivateLinkDerivedUnknownOnChange re-derives the endpoint blocks and
// private-link status when the private-link config changes.
func markPrivateLinkDerivedUnknownOnChange(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	plChanged, d := privateLinkConfigChanged(ctx, req.State, req.Plan)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() || !plChanged {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("kafka_api").AtName("all_seed_brokers"), types.ObjectUnknown(clustermodel.KafkaAPIAllSeedBrokersAttrTypes()))...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("http_proxy").AtName("all_urls"), types.ObjectUnknown(clustermodel.HTTPProxyAllUrlsAttrTypes()))...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("schema_registry").AtName("all_urls"), types.ObjectUnknown(clustermodel.SchemaRegistryAllUrlsAttrTypes()))...)
	for _, pl := range []struct {
		blockPath  path.Path
		statusType map[string]attr.Type
	}{
		{path.Root("aws_private_link"), clustermodel.AWSPrivateLinkStatusAttrTypes()},
		{path.Root("gcp_private_service_connect"), clustermodel.GCPPrivateServiceConnectStatusAttrTypes()},
		{path.Root("azure_private_link"), clustermodel.AzurePrivateLinkStatusAttrTypes()},
	} {
		var planVal types.Object
		resp.Diagnostics.Append(resp.Plan.GetAttribute(ctx, pl.blockPath, &planVal)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if planVal.IsNull() || planVal.IsUnknown() {
			continue
		}
		// A disabled block reads back with no server status; the status plan
		// modifier already set it known-null, so don't re-mark it unknown; that
		// would leave an unknown in state after the server drops the block.
		if enabled, ok := planVal.Attributes()["enabled"].(types.Bool); ok && !enabled.IsNull() && !enabled.IsUnknown() && !enabled.ValueBool() {
			continue
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, pl.blockPath.AtName("status"), types.ObjectUnknown(pl.statusType))...)
	}
}

func privateLinkConfigChanged(ctx context.Context, state tfsdk.State, plan tfsdk.Plan) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	for _, pc := range []struct {
		path      path.Path
		userAttrs []string
	}{
		{path.Root("aws_private_link"), []string{"enabled", "connect_console", "allowed_principals"}},
		{path.Root("gcp_private_service_connect"), []string{"enabled", "global_access_enabled", "consumer_accept_list"}},
		{path.Root("azure_private_link"), []string{"enabled", "connect_console", "allowed_subscriptions"}},
	} {
		var stateVal, planVal types.Object
		diags.Append(state.GetAttribute(ctx, pc.path, &stateVal)...)
		diags.Append(plan.GetAttribute(ctx, pc.path, &planVal)...)
		if diags.HasError() {
			return false, diags
		}
		if stateVal.IsNull() != planVal.IsNull() {
			return true, diags
		}
		if stateVal.IsNull() {
			continue
		}
		sa := stateVal.Attributes()
		pa := planVal.Attributes()
		for _, a := range pc.userAttrs {
			if !sa[a].Equal(pa[a]) {
				return true, diags
			}
		}
	}
	return false, diags
}

// logPrivateLinkResponse emits DEBUG-level presence flags for the
// PrivateLink-adjacent fields on a cluster response. URL values are
// intentionally omitted because endpoint FQDNs identify the customer's
// PrivateLink service.
func logPrivateLinkResponse(ctx context.Context, cl *controlplanev1.Cluster) {
	if pl := cl.GetAwsPrivateLink(); pl != nil {
		tflog.Debug(ctx, "cluster API response: aws_private_link", map[string]any{
			"enabled":         pl.GetEnabled(),
			"connect_console": pl.GetConnectConsole(),
			"has_status":      pl.HasStatus(),
		})
	}
	tflog.Debug(ctx, "cluster API response: endpoint presence", map[string]any{
		"kafka_api.all_seed_brokers": cl.GetKafkaApi().HasAllSeedBrokers(),
		"http_proxy.all_urls":        cl.GetHttpProxy().HasAllUrls(),
		"schema_registry.all_urls":   cl.GetSchemaRegistry().HasAllUrls(),
	})
}

// stateDescriptionSuffix renders the control plane's state_description for
// an error message, or nothing when the cluster carries none.
func stateDescriptionSuffix(cl *controlplanev1.Cluster) string {
	if d := utils.DescribeStatus(cl.GetStateDescription()); d != "" {
		return ": " + d
	}
	return ""
}

// keepGatewaySpelling plans no change for an api_gateway_access that names
// the mode state already holds in another spelling. Terraform accepts a
// planned value that differs from the configuration only when it is the
// prior value, which is what makes this legal.
func keepGatewaySpelling(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	attr := path.Root("api_gateway_access")
	var planned, prior types.String
	resp.Diagnostics.Append(resp.Plan.GetAttribute(ctx, attr, &planned)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, attr, &prior)...)
	if resp.Diagnostics.HasError() || planned.IsNull() || planned.IsUnknown() || prior.IsNull() || planned.Equal(prior) {
		return
	}
	want, okWant := enums.CanonicalNetworkAccessMode(planned.ValueString())
	have, okHave := enums.CanonicalNetworkAccessMode(prior.ValueString())
	if okWant && okHave && want == have {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, attr, prior)...)
	}
}
