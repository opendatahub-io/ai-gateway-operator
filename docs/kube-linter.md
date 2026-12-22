# kube-linter manifest validation

Pull requests lint every Kustomize root this repository ships, rendered the
way it is deployed, with pinned kube-linter (RHAI-138200, epic RHAI-51210).
Onboarded with the
[rhai-kube-linter skill](https://github.com/red-hat-data-services/rhoai-guardrail-skills/tree/main/.agents/skills/rhai-kube-linter)
at `b48118329104bc2d2f4707dd0dd8dbc884e402d6`.

Canonical local and CI command:

```bash
make lint-manifests
```

One profile: `make lint-manifests/<profile>` (list: `make print-lint-profiles`).
Custom-check fixtures (run after editing `.kube-linter.yaml`):

```bash
make lint-kube-linter-fixtures
```

| File | Role |
|---|---|
| `.kube-linter.yaml` | Check set, adapted from the baseline; every adaptation recorded inline |
| `hack/scripts/lint-manifests.sh` | Generic one-profile engine (skill template, unchanged apart from paths and pins) |
| `Makefile`, "Manifest lint" section | Profile registry: one target per profile, `print-lint-profiles` for CI |
| `.github/workflows/kube-linter.yml` | One matrix job per profile with SARIF upload to Code Scanning, plus a fixtures job |
| `test/kube-linter/` | Positive/negative fixture controls for the custom checks |

The registry sits in the root `Makefile` rather than an included
`hack/lint-manifests.mk`: both Dockerfiles `COPY Makefile` without `hack/`
and run `make build-bin`, so a plain `include` would break image builds.

Pins: kube-linter `v0.8.3` (`golang.stackrox.io/kube-linter`), Kustomize
`v5.8.1` (`sigs.k8s.io/kustomize/kustomize/v5`, the Makefile's own
`KUSTOMIZE_VERSION`), yq `v4.54.3` (null-document filter), all run through
module-pinned `go run`. No root declares `helmCharts`, so no Helm is needed.

## Scope

This is a module operator: opendatahub-operator deploys its overlay, and the
operator deploys the operand roots under `config/manifests/`: four vendored
components and the metering service, which is maintained in this repository.

| Profile | Root | Deployed by (provenance) | Findings |
|---|---|---|---|
| `ai-gateway-operator-odh` | `config/manifests/ai-gateway-operator/overlays/odh` | opendatahub-operator, `internal/controller/modules/aigateway/handler.go` `sourcePathByPlatform[OpenDataHub]` @ `543d84ee`; `manifests-config.yaml` `components.aigateway` (sourcePath `config`) | strict |
| `ai-gateway-operator-rhoai` | `config/manifests/ai-gateway-operator/overlays/rhoai` | same, `sourcePathByPlatform[SelfManagedRhoai]` and `[XKS]` | strict |
| `aigatewaycontroller-default` | `config/manifests/aigatewaycontroller/default` | this operator, `internal/controller/aigateway/aigateway.go` `aiGatewayControllerMI` | advisory |
| `maascontroller-default` | `config/manifests/maascontroller/default` | `maasMI` (OpenShift) | advisory |
| `maascontroller-xks` | `config/manifests/maascontroller/overlays/xks` | `maasMI` (`cluster.XKS`) | advisory |
| `batchgateway-base` | `config/manifests/batchgateway/base` | `batchMI` | advisory |
| `aigrid-crds` | `config/manifests/aigrid/crds` | `aiGridMI` | strict |
| `aigrid-openshift` | `config/manifests/aigrid/overlays/openshift` | `aiGridOperatorMI` | advisory |
| `metering-default` | `config/manifests/metering/default` | `meteringMI` (ODH) | strict |
| `metering-rhoai` | `config/manifests/metering/overlays/rhoai` | `meteringMI` (applications namespace `redhat-ods-applications`) | strict |

Vendored sources (`hack/scripts/get-manifests.sh` `COMPONENTS`, ODH refs):
ai-gateway-controller `stable@d4224ee0`, models-as-a-service
`stable@20bfa85b`, llm-d-batch-gateway-operator `main@068034df`,
praxis-ai-grid-operator `main@674d3a5f`. The operand trees are rewritten by
`make get-manifests`, so their findings are fixed upstream and re-vendored.
The metering manifests are not vendored: `make get-manifests` leaves them
alone and findings are fixed here, which is why both metering profiles are
strict.

### Covered files

- `ai-gateway-operator-*`: `config/crd/bases/components.platform.opendatahub.io_aigateways.yaml`;
  every file listed in `config/rbac/kustomization.yaml`;
  `config/manager/{manager,configmap}.yaml`;
  `config/manifests/ai-gateway-operator/base/*` (including `params.env`, the
  two Deployment patch files and the inline annotation patch) and the
  `odh`/`rhoai` overlay kustomizations.
- Operand profiles: everything reachable from each root's kustomization
  (`default` pulls in the component's `crd`, `rbac`, `manager`, `monitoring`,
  `webhook`, `policies`, ... as that kustomization lists them).

### Out of scope

| Path | Why |
|---|---|
| `config/default`, `config/openshift` | `make deploy` / local development only; its `crd`/`rbac`/`manager` inputs are covered through the ODH overlays |
| `config/webhook` | Empty kubebuilder scaffold: lists `manifests.yaml`/`service.yaml`, which controller-gen never writes (the operator has no webhooks); does not render |
| `config/network-policy`, `config/prometheus` | kubebuilder scaffolds referenced by no deployed root |
| `config/samples` | Samples |
| Other `config/manifests/*` roots (`batchgateway/{default,overlays,samples}`, ...) | Not a `SourcePath` the operator renders; reached only through the profiles above where included |
| `test/**` | Kind/e2e fixtures |

## Check selection

Baseline: opendatahub-operator
[`.kube-linter.yaml` @ `4558b260`](https://github.com/opendatahub-io/opendatahub-operator/blob/4558b26044ce3ed76719e6fb3461357decb5a0b6/.kube-linter.yaml),
as shipped by the skill. Adaptations, each recorded inline in `.kube-linter.yaml`:

- **Added** `dangling-service`, `dangling-networkpolicy`,
  `dangling-networkpolicypeer-podselector`, `mismatching-selector`: every profile
  renders workloads with their Services/NetworkPolicies in one stream. Silent
  on both operator profiles (one Service, no NetworkPolicy); they produce the
  operand selector findings below.
- **Kept** built-in `latest-tag` and **not** adopted the `:odh-stable`
  `mutable-tag` variant (ai-gateway-controller's adaptation): every image in
  every profile is a `params.env` placeholder replaced at deploy time
  (digest from opendatahub-operator, `RELATED_IMAGE_*` via this operator's
  `ApplyParams`), so `:odh-stable` would fire on every workload with no signal.
- **Omitted** (confirmed noise on single-replica, leader-elected controllers):
  `no-rolling-update-strategy`, `minimum-three-replicas`, `no-anti-affinity`,
  `dnsconfig-options`, `restart-policy`. Re-arm by moving a line into `include`.
- Custom checks unchanged from the baseline: `no-system-group-binding`,
  `sa-subject-namespace`, `sa-subject-exists`.

## Findings at onboarding

Classified from the final lint of each profile (kube-linter v0.8.3).

| Profile | Check | Object | Classification | Handling |
|---|---|---|---|---|
| ai-gateway-operator-* | `access-to-create-pods` | ClusterRoleBinding `ai-gateway-manager-rolebinding` | Expected requirement: creates operand Deployments, StatefulSets, Jobs and CronJobs | Annotation (below) |
| ai-gateway-operator-* | `access-to-secrets` | same | Expected requirement: `manager-role` must hold the operand ClusterRoles' secrets verbs (RBAC escalation rules) | Annotation (below) |
| ai-gateway-operator-* | `non-isolated-pod` | Deployment `ai-gateway-operator` | Rendering limit on DSCI-managed clusters: isolated at runtime by the default NetworkPolicy opendatahub-operator applies to the applications namespace, which this repo does not ship. Observed issue on xKS, where that policy does not exist | Annotation (below) until RHAI-154588 ships the operator's own policy; xKS gap recorded under coverage limits |
| ai-gateway-operator-* | `unset-cpu-requirements`, `unset-memory-requirements` | init container `copy-manifests` | Observed issue: no resources | Fixed: resources added |
| aigatewaycontroller-default | `access-to-create-pods`, `access-to-secrets` | ClusterRoleBinding `ai-gateway-controller-rolebinding` | Expected requirement | Advisory; annotated upstream by opendatahub-io/ai-gateway-controller#292 (RHAI-138192) |
| maascontroller-default, -xks | `access-to-create-pods`, `access-to-secrets` | ClusterRoleBinding `maas-controller-rolebinding` | Expected requirement (unconfirmed upstream) | Advisory; RHAI-138211 |
| maascontroller-default, -xks | `liveness-port`, `readiness-port` | Deployment `maas-controller` | Observed issue: probes target 8081, container declares no such port | Advisory; RHAI-138211 |
| maascontroller-default | `non-isolated-pod`, `dangling-networkpolicy` | Deployment / NetworkPolicy `maas-controller-allow-monitoring` | Rendering limit: the policy renders without a namespace, the Deployment in `opendatahub`; this operator forces one namespace at runtime | Advisory; RHAI-138211 (set the namespace upstream) |
| maascontroller-xks | `non-isolated-pod` | Deployment `maas-controller` | Observed issue: the xKS overlay ships no NetworkPolicy | Advisory; RHAI-138211 |
| maascontroller-default, -xks | `dangling-service` | Service `maas-controller-webhook-service` | Rendering limit: Service in `system`, Deployment in `opendatahub` | Advisory; RHAI-138211 |
| batchgateway-base | `access-to-create-pods`, `access-to-secrets` | ClusterRoleBinding `llm-d-batch-gateway-operator` | Expected requirement (unconfirmed upstream) | Advisory; upstream follow-up (no issue yet) |
| batchgateway-base | `non-isolated-pod`, `dangling-networkpolicy` | Deployment / NetworkPolicy `allow-metrics-traffic` | Rendering limit: policy has no namespace, Deployment is in `system` | Advisory; upstream follow-up |
| aigrid-openshift | `exposed-services`, `dangling-service` | Services `grid-operator-signals`, `grid-operator-swim` | Unresolved: selector-less `LoadBalancer` Services (grid peering design?) | Advisory; upstream follow-up |
| aigrid-openshift | `unset-cpu-requirements`, `unset-memory-requirements` | Deployment `grid-operator`, container `operator` | Observed issue: no resources | Advisory; upstream follow-up |
| aigrid-openshift | `dangling-networkpolicypeer-podselector` | NetworkPolicy `grid-operator` | Observed issue: peer selects `app.kubernetes.io/component=helm-test` pods that do not ship | Advisory; upstream follow-up |

`aigrid-crds`, `metering-default` and `metering-rhoai` have no findings.

## Fixes in this change

- `config/manager/manager.yaml`: `copy-manifests` init container gets the
  manager container's requests/limits, so the pod's effective request and
  limit (the larger of init and app containers) do not change.

No NetworkPolicy is added for the operator pod in this change; that work is
tracked in RHAI-154588. Until it lands, the `non-isolated-pod` exception
stands in: on DSCI-managed clusters the platform's default policy isolates
the pod at runtime. The policy needs its own design, because xKS has no
default policy and renders the same overlay as RHOAI: a policy written for
the OpenShift monitoring namespaces would be the pod's only one there and
would cut off metrics. See coverage limits.
[ODH-ADR-Operator-0016](https://github.com/opendatahub-io/architecture-decision-records/blob/main/architecture-decision-records/operator/ODH-ADR-Operator-0016-networkpolicy-platform-contract.md)
(Draft) expects each module bundle to ship a policy for its own operator pod.

## Exceptions

Object-level annotations only; every check stays enabled for all other objects.

| Object | Check | Why | Re-arm |
|---|---|---|---|
| ClusterRoleBinding `manager-rolebinding` (`config/rbac/role_binding.yaml`; hand-maintained, `make manifests` regenerates only `role.yaml`) | `access-to-create-pods` | Creates operand Deployments, StatefulSets, Jobs and CronJobs | Delete the annotation if `manager-role` stops granting those creates |
| same | `access-to-secrets` | Holds the union of the operand ClusterRoles' secrets verbs | Delete the annotation if the operand roles stop granting secrets access |
| Deployment `operator` (patch in `config/manifests/ai-gateway-operator/base/kustomization.yaml`, so only the ODH overlays carry it; `config/default` does not) | `non-isolated-pod` | On DSCI-managed clusters the operator runs in the DSCI applications namespace (`ODH_MODULE_OPERATOR_APPLICATIONS_NAMESPACE` is its own namespace), where opendatahub-operator's DSCI controller applies a default ingress NetworkPolicy that selects it (`ReconcileDefaultNetworkPolicy`, `internal/controller/dscinitialization/utils.go`; checked at `543d84ee` and at main `2c232a93`). It admits ODH-owned namespaces (the DSCI monitoring namespace among them), `openshift-monitoring`, the `monitoring` and `ingress` policy groups, `openshift-host-network` and `openshift-cluster-observability-operator`. Not true on xKS: see coverage limits | Delete the patch when RHAI-154588 ships the operator's own NetworkPolicy, or if the DSCI default policy goes away |

Advisory profiles (target-specific `KUBE_LINTER_FAIL_ON_FINDINGS = false` in
the Makefile): `aigatewaycontroller-default`, `maascontroller-default`,
`maascontroller-xks`, `batchgateway-base`, `aigrid-openshift`. Findings stay
visible in Code Scanning; render and lint errors still fail. Re-arm each by
deleting its override line once the profile lints clean after
`make update-refs-shas`.

A target-specific variable beats the environment, so
`KUBE_LINTER_FAIL_ON_FINDINGS=true make lint-manifests` (what CI does) keeps
these five advisory. A command-line variable beats the target-specific one, so
`make lint-manifests KUBE_LINTER_FAIL_ON_FINDINGS=true` runs every profile
strict: use it to see what re-arming a profile would break.

## Coverage limits

- **Advisory operand profiles do not block a regression.** A re-vendoring PR
  that brings, say, a privileged container into an operand warns but passes
  (fault-injected below). Re-arm profiles as their upstream repos get clean.
- **Static render, not the runtime render.** This operator moves operand
  objects into the applications namespace, adds labels, and substitutes images
  (`ApplyParams`) at runtime. The lint sees the checked-in render, which is why
  some operand findings are rendering limits. Modelling the runtime namespace
  in the lint render is a possible follow-up.
- Images are placeholders; digests after substitution are not checked.
- Runtime RBAC containment (whether `manager-role` exactly covers the operand
  roles), aggregated ClusterRoles, and identities the platform provides are
  not validated.
- `unset-cpu-requirements` checks `requests.cpu`; a missing `limits.cpu` is
  not caught.
- **`aigrid-crds` only proves the root renders.** It renders five
  CustomResourceDefinitions and no enabled check inspects CRDs; it is strict
  so a broken render or load fails, not because its content is linted.
- **An annotation silences its check for the whole object, including later
  changes.** If `manager-role` gains `create` on pods or DaemonSets, or wider
  secrets verbs, `manager-rolebinding` stays silent (fault-injected below).
  Review `config/rbac/role.yaml` diffs with that in mind.
- **The operator pod's network isolation is not linted, and on xKS it does
  not exist.** On DSCI-managed clusters it comes from the platform's default
  NetworkPolicy, which the `non-isolated-pod` annotation trusts and no profile
  renders. On xKS, opendatahub-operator runs with `RHAI_DISABLE_DSCI_RESOURCE`
  set (`config/rhaii/*/manager_patch.yaml`), which skips the DSCI controller
  (`cmd/main.go`), so nothing creates that policy while the `aigateway` module
  stays enabled. The pod then accepts ingress from the whole cluster and the
  annotation hides that finding, because xKS renders `overlays/rhoai`, the
  same overlay as RHOAI. Closing it needs an xKS-specific overlay (a change to
  `sourcePathByPlatform` in opendatahub-operator) or a policy designed for
  both platforms; tracked in RHAI-154588.
- `sa-subject-exists` skips a corpus with no ServiceAccounts (only
  `aigrid-crds`, which has no bindings).
- Custom-check gaps inherited from the baseline (no current profile hits any
  of them):
  - `no-system-group-binding` checks ClusterRoleBindings only; a RoleBinding to
    `system:authenticated` or `system:unauthenticated` passes.
  - `sa-subject-exists` assumes every ServiceAccount has `metadata.name`: one
    with only `generateName` makes the expression fail with an evaluation
    error, which fails the profile rather than passing it.
  - `sa-subject-exists` reports a RoleBinding whose subject and the matching
    ServiceAccount both lack a namespace (a false positive for a
    namespace-less base).
- No cluster deployment or runtime testing (L2/L3 scope).

## CI and branch protection

`.github/workflows/kube-linter.yml` runs on every pull request and on pushes to
`main`:

- `kube-linter fixtures` runs `make lint-kube-linter-fixtures`, so an edit
  that silences a custom check fails CI instead of leaving every profile green.
- The matrix discovers the profiles from `make print-lint-profiles` and runs
  `make lint-manifests/<profile>` per job with
  `KUBE_LINTER_FAIL_ON_FINDINGS=true`. Findings fail the five strict
  profiles' jobs; the five advisory profiles keep their Makefile override and
  fail only on render or lint errors.

Required status checks are the job names:

```text
kube-linter fixtures
kube-linter (ai-gateway-operator-odh)
kube-linter (ai-gateway-operator-rhoai)
kube-linter (aigatewaycontroller-default)
kube-linter (maascontroller-default)
kube-linter (maascontroller-xks)
kube-linter (batchgateway-base)
kube-linter (aigrid-crds)
kube-linter (aigrid-openshift)
kube-linter (metering-default)
kube-linter (metering-rhoai)
```

Adding a profile to the Makefile adds a job, which branch protection must then
list as well.

kube-linter's SARIF results carry no `level`, so Code Scanning reads them as
warnings, the advisory profiles' 26 included. If the repository's Code
Scanning rules block merges on warnings, those alerts could block PRs even
though the advisory jobs pass: check this on the first PR.

## Evidence

Custom-check fixtures (`make lint-kube-linter-fixtures`, kube-linter v0.8.3):

```text
PASS no-system-group-binding: system:authenticated group fires: 1 finding(s) for no-system-group-binding
PASS no-system-group-binding: non-system group and SA stay silent: silent
PASS sa-subject-namespace: namespace-less CRB subject fires: 1 finding(s) for sa-subject-namespace
PASS sa-subject-namespace: namespaced CRB subject and RoleBinding default stay silent: silent
PASS sa-subject-exists: cross-namespace RoleBinding subject fires: 1 finding(s) for sa-subject-exists
PASS sa-subject-exists: CRB subject in the wrong namespace fires: 1 finding(s) for sa-subject-exists
PASS sa-subject-exists: same-namespace and explicit-namespace subjects stay silent: silent
PASS sa-subject-exists: corpus without ServiceAccounts is skipped (coverage limit): silent
```

Breaking the `no-system-group-binding` expression makes its positive control
fail (`positive control exited 0, expected 1`), so the runner fails closed. A
positive fixture that also trips an unrelated check fails too (`1 finding(s)
from checks other than no-system-group-binding`).

`make lint-manifests` with `KUBE_LINTER_FAIL_ON_FINDINGS=true` (CI setting):

```text
kube-linter: [ai-gateway-operator-odh] clean
kube-linter: [ai-gateway-operator-rhoai] clean
kube-linter: WARNING [aigatewaycontroller-default] 2 finding(s)
kube-linter: WARNING [maascontroller-default] 7 finding(s)
kube-linter: WARNING [maascontroller-xks] 6 finding(s)
kube-linter: WARNING [batchgateway-base] 4 finding(s)
kube-linter: [aigrid-crds] clean
kube-linter: WARNING [aigrid-openshift] 7 finding(s)
kube-linter: [metering-default] clean
kube-linter: [metering-rhoai] clean
exit 0
```

`make lint-manifests KUBE_LINTER_FAIL_ON_FINDINGS=true` (command line) turns
the same five `WARNING` lines into `ERROR` and exits 2.

Fault injection against the onboarded lane:

| Injected fault | Profile | Result |
|---|---|---|
| `allowPrivilegeEscalation: true` on the operator's `manager` container | ai-gateway-operator-odh (strict) | fails: `privilege-escalation-container` |
| `:latest` operator image in `params.env` | ai-gateway-operator-rhoai (strict) | fails: `latest-tag` on both containers |
| `non-isolated-pod` annotation patch removed | ai-gateway-operator-rhoai (strict) | fails: `non-isolated-pod` |
| `allowPrivilegeEscalation: true` on the `metering-service` container | metering-default (strict) | fails: `privilege-escalation-container` |
| `manager-role` gains `create` on `pods` | ai-gateway-operator-odh (strict) | clean: the binding's annotation hides it (see coverage limits) |
| kustomization lists a missing file | batchgateway-base (advisory) | fails: render failed |
| `allowPrivilegeEscalation: true` in a vendored operand | aigatewaycontroller-default (advisory) | warns, passes (see coverage limits) |
| `KUBE_LINTER_FAIL_ON_FINDINGS=maybe` | any | fails: configuration error |
