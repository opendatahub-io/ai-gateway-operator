/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package aigateway

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiextensions-apiserver/pkg/apihelpers"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/opendatahub-io/opendatahub-operator/v2/api/common"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/cluster"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/controller/actions/dependency/certmanager"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/controller/conditions"
	odhtypes "github.com/opendatahub-io/opendatahub-operator/v2/pkg/controller/types"
	odhdeploy "github.com/opendatahub-io/opendatahub-operator/v2/pkg/deploy"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/manifests/kustomize"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/metadata/labels"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/utils/env"

	componentApi "github.com/opendatahub-io/ai-gateway-operator/api/components/v1alpha1"
	moduleconfig "github.com/opendatahub-io/ai-gateway-operator/pkg/config"
	"github.com/opendatahub-io/ai-gateway-operator/pkg/controller/status"
	"github.com/opendatahub-io/ai-gateway-operator/pkg/version"
)

// managedState is the ManagementState value that requests a sub-module be deployed.
const managedState = "Managed"

const (
	componentName = componentApi.AIGatewayComponentName

	rhoaiApplicationsNS   = "redhat-ods-applications"
	rhoaiInfrastructureNS = "redhat-ai-gateway-infra"
	odhApplicationsNS     = "opendatahub"
	odhInfrastructureNS   = "odh-ai-gateway-infra"

	// Platform upgrade handshake: the platform operator maintains
	// odh-<modulename>-config with data.platformVersion. After upgrade work
	// completes, the module echoes that version into status.releases as
	// name: "platform" so the platform can detect version alignment.
	platformConfigName  = "odh-" + componentApi.AIGatewayComponentName + "-config"
	platformVersionKey  = "platformVersion"
	platformReleaseName = "platform"

	// maasConfigName is the singleton Config anchor created by the maas-controller.
	maasConfigName = "default"

	// CA issuer group the xKS overlay's metrics Certificate requests. The
	// issuer name and kind come from the platform PKI configuration
	// (certmanager.DefaultBootstrapConfig / RHAI_ISSUER_REF_* env, with
	// ODH community defaults); these land in the overlay's params.env.
	defaultIssuerRefGroup = "cert-manager.io"
)

// maasConfigGVK identifies the MaaS Config CRD for dynamic watch registration.
var maasConfigGVK = schema.GroupVersionKind{
	Group:   "maas.opendatahub.io",
	Version: "v1alpha1",
	Kind:    "Config",
}

// deriveInfrastructureNamespace maps the applications namespace to the infrastructure
// namespace used for maas-api, postgres, and cross-namespace secret migration.
// Mirrors the logic in models-as-a-service maas-controller/cmd/manager/main.go:deriveInfraNamespace.
func deriveInfrastructureNamespace(appNs string) string {
	switch appNs {
	case rhoaiApplicationsNS:
		return rhoaiInfrastructureNS
	case odhApplicationsNS:
		return odhInfrastructureNS
	default:
		return appNs
	}
}

var batchGatewayImageParamMap = map[string]string{
	"LLM_D_BATCH_GATEWAY_OPERATOR_IMAGE":  "RELATED_IMAGE_ODH_LLM_D_BATCH_GATEWAY_OPERATOR_IMAGE",
	"LLM_D_BATCH_GATEWAY_APISERVER_IMAGE": "RELATED_IMAGE_ODH_LLM_D_BATCH_GATEWAY_APISERVER_IMAGE",
	"LLM_D_BATCH_GATEWAY_PROCESSOR_IMAGE": "RELATED_IMAGE_ODH_LLM_D_BATCH_GATEWAY_PROCESSOR_IMAGE",
	"LLM_D_BATCH_GATEWAY_GC_IMAGE":        "RELATED_IMAGE_ODH_LLM_D_BATCH_GATEWAY_GC_IMAGE",
	"LLM_D_ASYNC_IMAGE":                   "RELATED_IMAGE_ODH_LLM_D_ASYNC_IMAGE",
}

var maasImageParamMap = map[string]string{
	"maas-controller-image":          "RELATED_IMAGE_ODH_MAAS_CONTROLLER_IMAGE",
	"maas-api-image":                 "RELATED_IMAGE_ODH_MAAS_API_IMAGE",
	"maas-discovery-image":           "RELATED_IMAGE_ODH_MAAS_DISCOVERY_IMAGE",
	"payload-processing-image":       "RELATED_IMAGE_ODH_AI_GATEWAY_PAYLOAD_PROCESSING_IMAGE",
	"maas-api-key-cleanup-image":     "RELATED_IMAGE_UBI_MINIMAL_IMAGE",
	"usage-logs-tenancy-proxy-image": "RELATED_IMAGE_ODH_PYTHON_312_IMAGE",
}

var aiGatewayControllerImageParamMap = map[string]string{
	"ai-gateway-controller-image": "RELATED_IMAGE_ODH_AI_GATEWAY_CONTROLLER_IMAGE",
	"praxis-extproc-image":        "RELATED_IMAGE_ODH_PRAXIS_EXTPROC_IMAGE",
	"kube-auth-proxy-image":       "RELATED_IMAGE_ODH_KUBE_AUTH_PROXY_IMAGE",
}

var aiGridOperatorImageParamMap = map[string]string{
	"grid-operator-image": "RELATED_IMAGE_ODH_PRAXIS_AI_GRID_OPERATOR_IMAGE",
}

// deriveAIGridNamespace names the namespace the grid operator, its gateway and the site identity
// run in, beside the AI Gateway infrastructure namespace and out of the applications namespace.
func deriveAIGridNamespace(appNs string) string {
	switch appNs {
	case rhoaiApplicationsNS:
		return "redhat-ai-grid"
	case odhApplicationsNS:
		return "odh-ai-grid"
	}
	const suffix = "-ai-grid"
	if len(appNs)+len(suffix) <= validation.DNS1123LabelMaxLength {
		return appNs + suffix
	}
	// Too long for a namespace: shorten, with a hash of the full name to stay unique.
	h := fnv.New32a()
	_, _ = h.Write([]byte(appNs))
	hash := fmt.Sprintf("%08x", h.Sum32())
	base := strings.TrimRight(appNs[:validation.DNS1123LabelMaxLength-len(suffix)-len(hash)-1], "-")
	return base + "-" + hash + suffix
}

var meteringImageParamMap = map[string]string{
	"metering-service-image": "RELATED_IMAGE_ODH_AI_METERING_SERVICE_IMAGE",
}

// aiGridCRDSuffix is the API group suffix shared by all AI Grid CRDs.
const aiGridCRDSuffix = ".grid.praxis.fast"

// aiGridCRDNames are the CRDs vendored in config/manifests/aigrid/crds.
var aiGridCRDNames = []string{
	"agenttoolproviders" + aiGridCRDSuffix,
	"gridnetworks" + aiGridCRDSuffix,
	"gridsites" + aiGridCRDSuffix,
	"inferenceproviders" + aiGridCRDSuffix,
	"siteinvites" + aiGridCRDSuffix,
}

// Module holds process-lifetime state for the aigateway controller.
type Module struct {
	cfg                             *moduleconfig.Config
	version                         componentApi.SemVer
	batchGatewayManifestInfo        odhtypes.ManifestInfo
	maasManifestInfo                odhtypes.ManifestInfo
	maasParamsMI                    odhtypes.ManifestInfo
	aiGatewayControllerManifestInfo odhtypes.ManifestInfo
	aiGatewayControllerParamsMI     odhtypes.ManifestInfo
	aiGridManifestInfo              odhtypes.ManifestInfo
	aiGridOperatorManifestInfo      odhtypes.ManifestInfo
	// apiReader reads past the manager cache, for one-off lookups that must not
	// start an informer.
	apiReader            client.Reader
	meteringManifestInfo odhtypes.ManifestInfo
}

// NewModule creates a Module with one-shot computed state.
func NewModule(cfg *moduleconfig.Config) (*Module, error) {
	v, err := componentApi.NewSemVer(version.Version)
	if err != nil {
		return nil, fmt.Errorf("parsing module version %q: %w", version.Version, err)
	}

	batchMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "batchgateway",
		SourcePath: "base",
	}

	if err := odhdeploy.ApplyParams(batchMI.String(), "params.env", batchGatewayImageParamMap, nil); err != nil {
		return nil, fmt.Errorf("failed to update images on path %s: %w", batchMI, err)
	}

	maasSourcePath := "default"
	if cfg.PlatformType == string(cluster.XKS) {
		maasSourcePath = "overlays/xks"
	}

	maasMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "maascontroller",
		SourcePath: maasSourcePath,
	}

	// params.env lives in the default root and is shared by both variants:
	// the XKS overlay inherits it via a merge generator, so image overrides
	// always target the default path regardless of the rendered variant.
	maasParamsMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "maascontroller",
		SourcePath: "default",
	}

	if err := odhdeploy.ApplyParams(maasParamsMI.String(), "params.env", maasImageParamMap, nil); err != nil {
		return nil, fmt.Errorf("failed to update images on path %s: %w", maasParamsMI, err)
	}

	// On XKS the cert-manager issuer ref and the gateway namespace are
	// xKS-only params, merged into the base's maas-parameters ConfigMap. The
	// gateway namespace follows the applications namespace (the params
	// default is RHOAI-specific); the issuer defaults mirror kserve's module.
	if cfg.PlatformType == string(cluster.XKS) {
		if err := odhdeploy.ApplyParams(
			maasMI.String(),
			"params.env",
			nil,
			map[string]string{
				"ISSUER_REF_NAME":   certmanager.DefaultBootstrapConfig().CAIssuerName,
				"ISSUER_REF_KIND":   env.GetOrDefault(certmanager.EnvIssuerRefKind, certmanager.DefaultIssuerRefKind),
				"ISSUER_REF_GROUP":  defaultIssuerRefGroup,
				"gateway-namespace": cfg.ApplicationsNamespace,
			},
		); err != nil {
			return nil, fmt.Errorf("failed to update maas xKS params.env: %w", err)
		}
	}

	aiGatewayControllerSourcePath := "default"
	if cfg.PlatformType == string(cluster.XKS) {
		aiGatewayControllerSourcePath = "overlays/xks"
	}

	aiGatewayControllerMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "aigatewaycontroller",
		SourcePath: aiGatewayControllerSourcePath,
	}

	// params.env lives in the default root and is shared by both variants:
	// the XKS overlay inherits it, so image overrides always target the
	// default path regardless of the rendered variant.
	aiGatewayControllerParamsMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "aigatewaycontroller",
		SourcePath: "default",
	}

	if err := odhdeploy.ApplyParams(aiGatewayControllerParamsMI.String(), "params.env", aiGatewayControllerImageParamMap, nil); err != nil {
		return nil, fmt.Errorf("failed to update images on path %s: %w", aiGatewayControllerParamsMI, err)
	}

	// On XKS the controller's metrics cert comes from cert-manager instead
	// of OpenShift service-ca. The CA issuer is provided by the installer;
	// like kserve's module (buildCertManagerParams), write the issuer ref
	// into the overlay's params.env.
	if cfg.PlatformType == string(cluster.XKS) {
		if err := odhdeploy.ApplyParams(
			aiGatewayControllerMI.String(),
			"params.env",
			nil,
			map[string]string{
				"ISSUER_REF_NAME":  certmanager.DefaultBootstrapConfig().CAIssuerName,
				"ISSUER_REF_KIND":  env.GetOrDefault(certmanager.EnvIssuerRefKind, certmanager.DefaultIssuerRefKind),
				"ISSUER_REF_GROUP": defaultIssuerRefGroup,
			},
		); err != nil {
			return nil, fmt.Errorf("failed to update ai-gateway-controller xKS params.env: %w", err)
		}
	}

	// CRDs only: no images, no params.
	aiGridMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "aigrid",
		SourcePath: "crds",
	}

	// The grid operator, vendored as its generated platform base: the image comes
	// through params.env and the namespace from the render.
	aiGridOperatorMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "aigrid",
		SourcePath: "overlays/openshift",
	}

	if err := odhdeploy.ApplyParams(
		aiGridOperatorMI.String(),
		"params.env",
		aiGridOperatorImageParamMap,
		map[string]string{"namespace": deriveAIGridNamespace(cfg.ApplicationsNamespace)},
	); err != nil {
		return nil, fmt.Errorf("failed to update images on path %s: %w", aiGridOperatorMI, err)
	}

	meteringSourcePath := "default"
	if cfg.ApplicationsNamespace == rhoaiApplicationsNS {
		meteringSourcePath = "overlays/rhoai"
	}

	meteringMI := odhtypes.ManifestInfo{
		Path:       cfg.ManifestsPath,
		ContextDir: "metering",
		SourcePath: meteringSourcePath,
	}

	// Apply the image params to the shared base: the RHOAI overlay has no
	// params.env of its own, so applying there would silently drop the override.
	if err := odhdeploy.ApplyParams(path.Join(cfg.ManifestsPath, "metering", "default"), "params.env", meteringImageParamMap, nil); err != nil {
		return nil, fmt.Errorf("failed to update images on path %s: %w", meteringMI, err)
	}

	return &Module{
		cfg:                             cfg,
		version:                         v,
		batchGatewayManifestInfo:        batchMI,
		maasManifestInfo:                maasMI,
		maasParamsMI:                    maasParamsMI,
		aiGatewayControllerManifestInfo: aiGatewayControllerMI,
		aiGatewayControllerParamsMI:     aiGatewayControllerParamsMI,
		aiGridManifestInfo:              aiGridMI,
		aiGridOperatorManifestInfo:      aiGridOperatorMI,
		meteringManifestInfo:            meteringMI,
	}, nil
}

// initialize conditionally includes batch-gateway manifests based on CRD spec.
func (m *Module) initialize(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
	obj, ok := rr.Instance.(*componentApi.AIGateway)
	if !ok {
		return fmt.Errorf("instance is not an AIGateway")
	}

	if obj.Spec.BatchGateway.ManagementState == managedState {
		rr.Manifests = append(rr.Manifests, m.batchGatewayManifestInfo)

		if err := odhdeploy.ApplyParams(
			m.batchGatewayManifestInfo.String(),
			"params.env",
			nil,
			map[string]string{"namespace": m.cfg.ApplicationsNamespace},
		); err != nil {
			return fmt.Errorf("failed to update batch-gateway params.env: %w", err)
		}
	}

	// CRDs first, so the operator finds its kinds established.
	if obj.Spec.AIGrid.ManagementState == managedState {
		if rr.Client == nil {
			return errors.New("reconciliation client is nil")
		}
		gridNs := deriveAIGridNamespace(m.cfg.ApplicationsNamespace)
		if err := ensureNamespace(ctx, rr.Client, gridNs); err != nil {
			return fmt.Errorf("ensure namespace %s: %w", gridNs, err)
		}
		rr.Manifests = append(rr.Manifests, m.aiGridManifestInfo)
	}

	if obj.Spec.Metering.ManagementState == managedState {
		rr.Manifests = append(rr.Manifests, m.meteringManifestInfo)
	}

	keepMaaSInstalled := obj.Spec.ModelsAsAService.ManagementState == managedState
	if !keepMaaSInstalled && obj.Spec.ModelsAsAService.ManagementState == removedState {
		var err error
		keepMaaSInstalled, err = m.shouldKeepMaaSInstalled(ctx, rr)
		if err != nil {
			return fmt.Errorf("determine MaaS teardown state: %w", err)
		}
	}

	if keepMaaSInstalled {
		rr.Manifests = append(rr.Manifests, m.maasManifestInfo)

		if rr.Client == nil {
			return fmt.Errorf("reconciliation client is nil")
		}

		// opendatahub-operator injects MONITORING_NAMESPACE (sourced from
		// DSCI.Spec.Monitoring.Namespace) onto this Deployment's container env
		// as part of its module env-injection contract. When absent (e.g. this
		// operator running standalone without ODH orchestration), fall back to
		// the default value already present in params.env.
		monitoringNamespace := os.Getenv("MONITORING_NAMESPACE")

		infraNs := deriveInfrastructureNamespace(m.cfg.ApplicationsNamespace)
		params := map[string]string{
			"namespace":                m.cfg.ApplicationsNamespace,
			"infrastructure-namespace": infraNs,
		}
		if monitoringNamespace != "" {
			params["monitoring-namespace"] = monitoringNamespace
		}

		// params.env lives in the default root and is inherited by the XKS
		// overlay, so overrides target that path for both variants.
		if err := odhdeploy.ApplyParams(
			m.maasParamsMI.String(),
			"params.env",
			nil,
			params,
		); err != nil {
			return fmt.Errorf("failed to update maas params.env: %w", err)
		}

		// ai-gateway-controller is maas-controller's sibling: same toggle,
		// same teardown-grace-period window (it stays installed until MaaS
		// finishes its own self-teardown, since praxis-extproc may still be
		// serving traffic MaaS's teardown depends on). No dedicated
		// ManagementState field for it yet — see DESIGN discussion.
		rr.Manifests = append(rr.Manifests, m.aiGatewayControllerManifestInfo)

		// params.env lives in the default root and is inherited by the XKS
		// overlay, so overrides target that path for both variants.
		if err := odhdeploy.ApplyParams(
			m.aiGatewayControllerParamsMI.String(),
			"params.env",
			nil,
			map[string]string{"namespace": m.cfg.ApplicationsNamespace},
		); err != nil {
			return fmt.Errorf("failed to update ai-gateway-controller params.env: %w", err)
		}
	}

	return nil
}

// anySubModuleManaged reports whether at least one AIGateway sub-module is set to Managed.
func anySubModuleManaged(obj *componentApi.AIGateway) bool {
	return obj.Spec.BatchGateway.ManagementState == managedState ||
		obj.Spec.ModelsAsAService.ManagementState == managedState ||
		obj.Spec.AIGrid.ManagementState == managedState ||
		obj.Spec.Metering.ManagementState == managedState
}

// aiGridOnly reports whether aiGrid is the only Managed sub-module.
func aiGridOnly(obj *componentApi.AIGateway) bool {
	return obj.Spec.AIGrid.ManagementState == managedState &&
		obj.Spec.ModelsAsAService.ManagementState != managedState &&
		obj.Spec.BatchGateway.ManagementState != managedState
}

// aiGridOnlyDeploymentsAvailable sets DeploymentsAvailable from the grid operator. The generic
// deployments action lists only the applications namespace, where aiGrid alone deploys nothing.
func (m *Module) aiGridOnlyDeploymentsAvailable(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
	// Deployments still in the applications namespace, such as a removed MaaS tearing down, keep
	// the generic result when it reports them unavailable.
	counted, err := m.applicationsNamespaceDeployments(ctx, rr)
	if err != nil {
		return err
	}
	if generic := rr.Conditions.GetCondition(status.ConditionDeploymentsAvailable); counted > 0 &&
		(generic == nil || generic.Status != metav1.ConditionTrue) {
		return nil
	}
	ready, err := deploymentAvailable(ctx, rr, aiGridOperatorDeploymentName, deriveAIGridNamespace(m.cfg.ApplicationsNamespace))
	if err != nil {
		return fmt.Errorf("checking %s Deployment: %w", aiGridOperatorDeploymentName, err)
	}
	if ready {
		rr.Conditions.MarkTrue(status.ConditionDeploymentsAvailable)
		return nil
	}
	rr.Conditions.MarkFalse(
		status.ConditionDeploymentsAvailable,
		conditions.WithReason(status.SubModuleNotReadyReason),
		conditions.WithMessage("aiGrid is Managed but the grid operator is not yet available"),
	)
	return nil
}

// applicationsNamespaceDeployments counts the Deployments the generic deployments action lists.
func (m *Module) applicationsNamespaceDeployments(ctx context.Context, rr *odhtypes.ReconciliationRequest) (int, error) {
	if rr.Client == nil {
		return 0, nil
	}
	deployments := &appsv1.DeploymentList{}
	if err := rr.Client.List(ctx, deployments,
		client.InNamespace(m.cfg.ApplicationsNamespace),
		client.MatchingLabels{labels.K8SCommon.PartOf: componentName},
	); err != nil {
		return 0, fmt.Errorf("listing %s Deployments: %w", componentName, err)
	}
	return len(deployments.Items), nil
}

// force to set the DeploymentsAvailable condition to Info level from Error
// this makes operator not flag AIGateway CR status to False, thus opendatahub-operator wont set ModuleStatus to False
func (m *Module) overWriteCondition(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
	obj, ok := rr.Instance.(*componentApi.AIGateway)
	if !ok {
		return fmt.Errorf("instance is not an AIGateway")
	}

	if aiGridOnly(obj) {
		return m.aiGridOnlyDeploymentsAvailable(ctx, rr)
	}

	if meteringOnlyManaged(obj) {
		// reportSubModuleStatus runs before this action and already observed
		// the Deployment once. Reuse that observation so both conditions
		// describe the same state: a second read can straddle a rollout and
		// publish MeteringReady=False alongside DeploymentsAvailable=True.
		ready := false
		if cond := rr.Conditions.GetCondition(status.ConditionMeteringReady); cond != nil {
			ready = cond.Status == metav1.ConditionTrue
		} else {
			var err error
			ready, err = deploymentAvailable(ctx, rr, meteringServiceDeploymentName,
				deriveInfrastructureNamespace(m.cfg.ApplicationsNamespace))
			if err != nil {
				return fmt.Errorf("checking %s Deployment: %w", meteringServiceDeploymentName, err)
			}
		}
		if ready {
			rr.Conditions.MarkTrue(status.ConditionDeploymentsAvailable)
		} else {
			rr.Conditions.MarkFalse(
				status.ConditionDeploymentsAvailable,
				conditions.WithReason(status.SubModuleNotReadyReason),
				conditions.WithMessage("metering is Managed but the deployment is not yet available"),
			)
		}

		return nil
	}

	if anySubModuleManaged(obj) {
		return nil
	}

	if rr.Client != nil {
		maasRemovalPending, err := m.maasRemovalPending(ctx, rr.Client)
		if err != nil {
			return fmt.Errorf("determine MaaS removal progress: %w", err)
		}
		if maasRemovalPending {
			rr.Conditions.MarkFalse(
				status.ConditionDeploymentsAvailable,
				conditions.WithSeverity(common.ConditionSeverityInfo),
				conditions.WithReason(status.MaaSRemovalInProgressReason),
				conditions.WithMessage("MaaS removal is in progress; waiting for remaining resources to be deleted"),
			)

			return nil
		}
	}

	rr.Conditions.MarkFalse(
		status.ConditionDeploymentsAvailable,
		conditions.WithSeverity(common.ConditionSeverityInfo),
		conditions.WithReason(status.NoSubModuleManagedReason),
		conditions.WithMessage("No sub-module is Managed; nothing to deploy"),
	)

	return nil
}

// deploymentAvailable reports whether the named Deployment in ns has at least
// one ready replica. NotFound is treated as (false, nil) — normal while a
// sub-module is starting up. Any other error is propagated so the reconciler
// requeues rather than silently sticking the condition on NotReady.
func deploymentAvailable(ctx context.Context, rr *odhtypes.ReconciliationRequest, name, ns string) (bool, error) {
	if rr.Client == nil {
		return false, nil
	}
	deploy := &appsv1.Deployment{}
	if err := rr.Client.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, deploy); err != nil {
		if k8serr.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return deploy.Status.ReadyReplicas >= 1, nil
}

// maasConfigReady reads Config/default and reports whether its Ready condition is True.
// Uses unstructured to avoid a Go module dependency on the maas-controller API package.
//
// Returns ("", true, nil) when Ready=True or when Config/its CRD doesn't exist yet
// (bootstrap in progress — the controller will create it shortly and the next reconcile
// will recheck). Returns (message, false, nil) when Ready=False.
// Propagates unexpected GET errors.
func maasConfigReady(ctx context.Context, c client.Client) (string, bool, error) {
	if c == nil {
		return "", true, nil
	}
	cfg := &unstructured.Unstructured{}
	cfg.SetGroupVersionKind(maasConfigGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: maasConfigName}, cfg); err != nil {
		// Config object not found or its CRD not yet installed — both are
		// transient states during bootstrap. Don't block readiness.
		if k8serr.IsNotFound(err) || apimeta.IsNoMatchError(err) {
			return "", true, nil
		}
		return "", false, err
	}
	rawConditions, _, _ := unstructured.NestedSlice(cfg.Object, "status", "conditions")
	for _, item := range rawConditions {
		cond, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cond["type"] != "Ready" {
			continue
		}
		if cond["status"] == "True" {
			return "", true, nil
		}
		msg, _ := cond["message"].(string)
		if msg == "" {
			msg = "MaaS operands are not ready; check Config/default status for details"
		}
		return msg, false, nil
	}
	// No Ready condition set yet — still bootstrapping.
	return "", true, nil
}

// tenantsHealthFromConfig reads the TenantsHealthy condition from Config/default status.
// The maas-controller aggregates all AITenant Ready conditions into this condition
// using the ADR ODH-ADR-MS-0003 three-state model (Healthy/Degraded/Blocked).
//
// Returns (reason, message, healthy, err). When Config or the CRD doesn't exist yet
// (bootstrap in progress), returns ("", "", true, nil) — same as maasConfigReady.
func tenantsHealthFromConfig(ctx context.Context, c client.Client) (reason, msg string, healthy bool, err error) {
	if c == nil {
		return "", "", true, nil
	}
	cfg := &unstructured.Unstructured{}
	cfg.SetGroupVersionKind(maasConfigGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: maasConfigName}, cfg); err != nil {
		if k8serr.IsNotFound(err) || apimeta.IsNoMatchError(err) {
			return "", "", true, nil
		}
		return "", "", false, err
	}
	rawConditions, _, _ := unstructured.NestedSlice(cfg.Object, "status", "conditions")
	for _, item := range rawConditions {
		cond, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cond["type"] != "TenantsHealthy" {
			continue
		}
		r, _ := cond["reason"].(string)
		m, _ := cond["message"].(string)
		if cond["status"] == "True" {
			return r, m, true, nil
		}
		if m == "" {
			m = "tenant health check failed; check Config/default status for details"
		}
		return r, m, false, nil
	}
	// No TenantsHealthy condition set yet — still bootstrapping.
	return "", "", true, nil
}

// crdsEstablished reports whether every named CRD exists and is Established.
func crdsEstablished(ctx context.Context, c client.Client, names []string) (bool, error) {
	if c == nil {
		return false, nil
	}
	for _, name := range names {
		crd := &extv1.CustomResourceDefinition{}
		if err := c.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
			if k8serr.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		if !apihelpers.IsCRDConditionTrue(crd, extv1.Established) {
			return false, nil
		}
	}
	return true, nil
}

// reportSubModuleStatus sets per-sub-module Ready conditions on the AIGateway CR.
// Each condition is derived from its specific Deployment so that the conditions
// are independent — one sub-module failing does not affect another's condition.
func (m *Module) reportSubModuleStatus(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
	obj, ok := rr.Instance.(*componentApi.AIGateway)
	if !ok {
		return fmt.Errorf("instance is not an AIGateway")
	}

	ns := m.cfg.ApplicationsNamespace

	// ModelsAsAServiceReady — reflects the readyReplicas of both the
	// modelsAsAService sub-module Deployment (maas-controller) and its
	// ai-gateway-controller sibling (bound to the same ManagementState toggle;
	// see initialize). When both are ready, also checks Config.status.conditions[Ready]
	// to surface operand-level configuration errors (missing gateway, postgres secret,
	// Authorino CRD) in the DSC.
	if obj.Spec.ModelsAsAService.ManagementState == managedState {
		maasReady, err := deploymentAvailable(ctx, rr, maasControllerDeploymentName, ns)
		if err != nil {
			return fmt.Errorf("checking %s Deployment: %w", maasControllerDeploymentName, err)
		}
		aiGatewayControllerReady, err := deploymentAvailable(ctx, rr, aiGatewayControllerDeploymentName, ns)
		if err != nil {
			return fmt.Errorf("checking %s Deployment: %w", aiGatewayControllerDeploymentName, err)
		}
		ready := maasReady && aiGatewayControllerReady
		if ready {
			configMsg, configReady, err := maasConfigReady(ctx, rr.Client)
			if err != nil {
				return fmt.Errorf("checking MaaS Config operand status: %w", err)
			}
			if configReady {
				rr.Conditions.MarkTrue(
					status.ConditionModelsAsAServiceReady,
					conditions.WithReason(status.SubModuleReadyReason),
					conditions.WithMessage("modelsAsAService is Managed and deployments are available"),
				)
			} else {
				rr.Conditions.MarkFalse(
					status.ConditionModelsAsAServiceReady,
					conditions.WithReason(status.SubModuleNotReadyReason),
					conditions.WithMessage("%s", configMsg),
				)
			}
		} else {
			rr.Conditions.MarkFalse(
				status.ConditionModelsAsAServiceReady,
				conditions.WithReason(status.SubModuleNotReadyReason),
				conditions.WithMessage("modelsAsAService is Managed but deployments are not yet available"),
			)
		}
	} else {
		rr.Conditions.MarkFalse(
			status.ConditionModelsAsAServiceReady,
			conditions.WithSeverity(common.ConditionSeverityInfo),
			conditions.WithReason(status.SubModuleRemovedReason),
			conditions.WithMessage("modelsAsAService ManagementState is Removed"),
		)
	}

	// TenantsHealthy — mirrors the TenantsHealthy condition from Config/default status.
	// The maas-controller aggregates all AITenant Ready conditions into that condition
	// using the ADR ODH-ADR-MS-0003 three-state model (Healthy / Degraded / Blocked).
	if obj.Spec.ModelsAsAService.ManagementState == managedState {
		reason, msg, healthy, err := tenantsHealthFromConfig(ctx, rr.Client)
		if err != nil {
			return fmt.Errorf("checking tenant health from Config: %w", err)
		}
		if healthy {
			r := status.TenantsHealthyReason
			if reason == status.TenantsNoneReason {
				r = status.TenantsNoneReason
			} else if reason != "" {
				r = reason
			}
			rr.Conditions.MarkTrue(
				status.ConditionTenantsHealthy,
				conditions.WithReason(r),
				conditions.WithMessage("%s", msg),
			)
		} else {
			r := status.TenantsDegradedReason
			if reason == status.TenantsBlockedReason {
				r = status.TenantsBlockedReason
			} else if reason != "" {
				r = reason
			}
			rr.Conditions.MarkFalse(
				status.ConditionTenantsHealthy,
				conditions.WithReason(r),
				conditions.WithMessage("%s", msg),
			)
		}
	} else {
		rr.Conditions.MarkFalse(
			status.ConditionTenantsHealthy,
			conditions.WithSeverity(common.ConditionSeverityInfo),
			conditions.WithReason(status.SubModuleRemovedReason),
			conditions.WithMessage("modelsAsAService ManagementState is Removed; tenant health not applicable"),
		)
	}

	// BatchGatewayReady — reflects the readyReplicas of the batchGateway sub-module Deployment.
	if obj.Spec.BatchGateway.ManagementState == managedState {
		ready, err := deploymentAvailable(ctx, rr, batchGatewayOperatorDeploymentName, ns)
		if err != nil {
			return fmt.Errorf("checking %s Deployment: %w", batchGatewayOperatorDeploymentName, err)
		}
		if ready {
			rr.Conditions.MarkTrue(
				status.ConditionBatchGatewayReady,
				conditions.WithReason(status.SubModuleReadyReason),
				conditions.WithMessage("batchGateway is Managed and deployments are available"),
			)
		} else {
			rr.Conditions.MarkFalse(
				status.ConditionBatchGatewayReady,
				conditions.WithReason(status.SubModuleNotReadyReason),
				conditions.WithMessage("batchGateway is Managed but deployments are not yet available"),
			)
		}
	} else {
		rr.Conditions.MarkFalse(
			status.ConditionBatchGatewayReady,
			conditions.WithSeverity(common.ConditionSeverityInfo),
			conditions.WithReason(status.SubModuleRemovedReason),
			conditions.WithMessage("batchGateway ManagementState is Removed"),
		)
	}

	// AIGridReady — the AI Grid CRDs are Established and the grid operator is available.
	if obj.Spec.AIGrid.ManagementState == managedState {
		crdsReady, err := crdsEstablished(ctx, rr.Client, aiGridCRDNames)
		if err != nil {
			return fmt.Errorf("checking AI Grid CRDs: %w", err)
		}
		operatorReady, err := deploymentAvailable(ctx, rr, aiGridOperatorDeploymentName, deriveAIGridNamespace(m.cfg.ApplicationsNamespace))
		if err != nil {
			return fmt.Errorf("checking %s Deployment: %w", aiGridOperatorDeploymentName, err)
		}
		switch {
		case crdsReady && operatorReady:
			rr.Conditions.MarkTrue(
				status.ConditionAIGridReady,
				conditions.WithReason(status.SubModuleReadyReason),
				conditions.WithMessage("aiGrid is Managed, CRDs are established and the grid operator is available"),
			)
		case !crdsReady:
			rr.Conditions.MarkFalse(
				status.ConditionAIGridReady,
				conditions.WithReason(status.SubModuleNotReadyReason),
				conditions.WithMessage("aiGrid is Managed but CRDs are not yet established"),
			)
		default:
			rr.Conditions.MarkFalse(
				status.ConditionAIGridReady,
				conditions.WithReason(status.SubModuleNotReadyReason),
				conditions.WithMessage("aiGrid is Managed but the grid operator is not yet available"),
			)
		}
	} else {
		rr.Conditions.MarkFalse(
			status.ConditionAIGridReady,
			conditions.WithSeverity(common.ConditionSeverityInfo),
			conditions.WithReason(status.SubModuleRemovedReason),
			conditions.WithMessage("aiGrid ManagementState is Removed; the grid operator is removed and CRDs are kept"),
		)
	}

	// MeteringReady — reflects the readyReplicas of the AI Metering Service
	// Deployment, which runs in the shared infrastructure namespace.
	if obj.Spec.Metering.ManagementState == managedState {
		ready, err := deploymentAvailable(ctx, rr, meteringServiceDeploymentName, deriveInfrastructureNamespace(ns))
		if err != nil {
			return fmt.Errorf("checking %s Deployment: %w", meteringServiceDeploymentName, err)
		}
		if ready {
			rr.Conditions.MarkTrue(
				status.ConditionMeteringReady,
				conditions.WithReason(status.SubModuleReadyReason),
				conditions.WithMessage("metering is Managed and the deployment is available"),
			)
		} else {
			// Metering is an opt-in, off-the-data-path sub-component: it does
			// not gate the aggregate DeploymentsAvailable/Ready, only its own
			// condition. shortcut: gate Ready on metering once it is GA and
			// enabled by default.
			rr.Conditions.MarkFalse(
				status.ConditionMeteringReady,
				conditions.WithReason(status.SubModuleNotReadyReason),
				conditions.WithMessage("metering is Managed but the deployment is not yet available"),
			)
		}
	} else {
		rr.Conditions.MarkFalse(
			status.ConditionMeteringReady,
			conditions.WithSeverity(common.ConditionSeverityInfo),
			conditions.WithReason(status.SubModuleRemovedReason),
			conditions.WithMessage("metering ManagementState is Removed"),
		)
	}

	return nil
}

// reportStatus populates the module status with version, platform,
// and source information. When the platform config ConfigMap is present,
// it also records the platform version in status.releases (upgrade handshake).
func (m *Module) reportStatus(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
	obj, ok := rr.Instance.(*componentApi.AIGateway)
	if !ok {
		return fmt.Errorf("instance is not an AIGateway")
	}

	obj.Status.Module = componentApi.ModuleStatus{
		Version:     m.version,
		BuildSource: version.Repo + "@" + version.Branch + "/" + version.Commit,
		Platform:    componentApi.PlatformName(rr.Release.Name),
	}

	var sources []componentApi.SourceStatus

	for _, manifest := range rr.Manifests {
		sources = append(sources, componentApi.SourceStatus{
			Path:     manifest.String(),
			Renderer: componentApi.SourceRendererKustomize,
		})
	}

	for _, t := range rr.Templates {
		sources = append(sources, componentApi.SourceStatus{
			Path:     t.Path,
			Renderer: componentApi.SourceRendererTemplate,
		})
	}

	for _, h := range rr.HelmCharts {
		sources = append(sources, componentApi.SourceStatus{
			Path:     h.Chart,
			Renderer: componentApi.SourceRendererHelm,
		})
	}

	sort.Slice(sources, func(i int, j int) bool {
		if sources[i].Path == sources[j].Path {
			return sources[i].Renderer < sources[j].Renderer
		}

		return sources[i].Path < sources[j].Path
	})

	obj.Status.Module.Sources = sources

	// Upgrade handshake: echo platformVersion into status.releases only after
	// earlier actions (including upgradeIfNeeded) have succeeded. Clear any
	// stale platform entry when the ConfigMap is absent or the key is missing
	// (deletion, key removal, or pre-handshake platforms).
	if platformVersion := m.getPlatformVersion(ctx, rr); platformVersion != "" {
		setPlatformRelease(obj, platformVersion)
	} else {
		clearPlatformRelease(obj)
	}

	return nil
}

// getPlatformVersion reads data.platformVersion from the platform-managed
// odh-aigateway-config ConfigMap. Returns "" when the ConfigMap is missing
// or unreadable so older platforms remain compatible.
func (m *Module) getPlatformVersion(ctx context.Context, rr *odhtypes.ReconciliationRequest) string {
	log := logf.FromContext(ctx)

	cm := &corev1.ConfigMap{}
	if err := rr.Client.Get(ctx, types.NamespacedName{
		Namespace: m.cfg.ApplicationsNamespace,
		Name:      platformConfigName,
	}, cm); err != nil {
		if !k8serr.IsNotFound(err) {
			log.Error(err, "Failed to read platform config ConfigMap", "name", platformConfigName)
		}
		return ""
	}

	v := cm.Data[platformVersionKey]
	if v == "" {
		log.V(1).Info("Platform config ConfigMap has no platformVersion key", "name", platformConfigName)
	}

	return v
}

func getPlatformRelease(instance *componentApi.AIGateway) common.ComponentRelease {
	for _, r := range instance.Status.Releases {
		if r.Name == platformReleaseName {
			return r
		}
	}
	return common.ComponentRelease{}
}

func setPlatformRelease(instance *componentApi.AIGateway, platformVersion string) {
	for i, r := range instance.Status.Releases {
		if r.Name == platformReleaseName {
			instance.Status.Releases[i].Version = platformVersion
			return
		}
	}
	instance.Status.Releases = append(instance.Status.Releases, common.ComponentRelease{
		Name:    platformReleaseName,
		Version: platformVersion,
	})
}

// clearPlatformRelease removes the platform release entry from status.releases.
// Called when the platform config ConfigMap is absent or lacks the platformVersion
// key, ensuring a previously stamped version does not linger after deletion.
func clearPlatformRelease(instance *componentApi.AIGateway) {
	result := make([]common.ComponentRelease, 0, len(instance.Status.Releases))
	for _, r := range instance.Status.Releases {
		if r.Name != platformReleaseName {
			result = append(result, r)
		}
	}
	instance.Status.Releases = result
}

// withPreservedPlatformRelease wraps the metadata releases action so a failed
// reconcile cannot wipe the existing platform handshake entry. The reconciler
// always patches status even when an action fails; releases.NewAction replaces
// the entire releases list, so we re-attach the previous platform version until
// reportStatus advances it after a successful reconcile.
func withPreservedPlatformRelease(
	inner func(context.Context, *odhtypes.ReconciliationRequest) error,
) func(context.Context, *odhtypes.ReconciliationRequest) error {
	return func(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
		obj, ok := rr.Instance.(*componentApi.AIGateway)
		if !ok {
			return fmt.Errorf("instance is not an AIGateway")
		}

		prev := getPlatformRelease(obj)

		err := inner(ctx, rr)

		// Always re-attach the previous platform version — whether inner
		// succeeded or failed. releases.NewAction replaces the full releases
		// list, so without this the platform handshake entry is wiped on
		// every reconcile. reportStatus advances the version only after all
		// actions complete successfully.
		if prev.Version != "" {
			setPlatformRelease(obj, prev.Version)
		}

		return err
	}
}

// aiGridCRDPredicate matches AI Grid CRDs. CRDs carry no owner refs, so Owns
// alone never requeues on their Established status change.
func aiGridCRDPredicate(o client.Object) bool {
	return strings.HasSuffix(o.GetName(), aiGridCRDSuffix)
}

// platformConfigMapPredicate returns a predicate function that matches only the
// platform-managed odh-aigateway-config ConfigMap in the given applications namespace.
// The controller uses this to scope the ConfigMap watch, so changes to platformVersion
// trigger a reconcile of the singleton AIGateway CR.
func platformConfigMapPredicate(ns string) func(client.Object) bool {
	return func(o client.Object) bool {
		return o.GetName() == platformConfigName && o.GetNamespace() == ns
	}
}

// renderAIGridOperator renders the grid operator into its own namespace. The shared render
// forces the applications namespace, and ManifestInfo.Namespace breaks the render path.
func (m *Module) renderAIGridOperator(_ context.Context, rr *odhtypes.ReconciliationRequest) error {
	obj, ok := rr.Instance.(*componentApi.AIGateway)
	if !ok {
		return errors.New("instance is not an AIGateway")
	}
	if obj.Spec.AIGrid.ManagementState != managedState {
		return nil
	}

	objs, err := kustomize.NewEngine().Render(
		m.aiGridOperatorManifestInfo.String(),
		kustomize.WithNamespace(deriveAIGridNamespace(m.cfg.ApplicationsNamespace)),
		kustomize.WithLabel(labels.ODH.Component(componentName), labels.True),
		kustomize.WithLabel(labels.K8SCommon.PartOf, componentName),
	)
	if err != nil {
		return fmt.Errorf("render grid operator: %w", err)
	}
	rr.Resources = append(rr.Resources, objs...)

	return nil
}

// setMeteringNamespace pins the Metering Service resources to the shared
// infrastructure namespace after rendering. The module renderer otherwise
// applies them to the applications namespace.
func (m *Module) setMeteringNamespace(ctx context.Context, rr *odhtypes.ReconciliationRequest) error {
	ns := deriveInfrastructureNamespace(m.cfg.ApplicationsNamespace)
	pinned := false
	for i := range rr.Resources {
		resource := &rr.Resources[i]
		if resource.GetLabels()["app.kubernetes.io/name"] == meteringServiceDeploymentName {
			resource.SetNamespace(ns)
			pinned = true
		}
	}
	if !pinned {
		// Metering is Removed: nothing needs the namespace, and creating or
		// relabelling one on teardown would leak ownership markers.
		return nil
	}
	if ns == m.cfg.ApplicationsNamespace {
		// A custom applications namespace makes the infrastructure namespace
		// the same object. It already exists and is owned by whatever manages
		// the applications namespace; do not relabel it as generated
		// infrastructure.
		return nil
	}
	if err := ensureNamespace(ctx, rr.Client, ns); err != nil {
		return fmt.Errorf("ensure metering infrastructure namespace %s: %w", ns, err)
	}
	return nil
}

// meteringOnlyManaged reports whether metering is the only managed sub-module.
func meteringOnlyManaged(obj *componentApi.AIGateway) bool {
	return obj.Spec.Metering.ManagementState == managedState &&
		obj.Spec.BatchGateway.ManagementState != managedState &&
		obj.Spec.ModelsAsAService.ManagementState != managedState &&
		obj.Spec.AIGrid.ManagementState != managedState
}
