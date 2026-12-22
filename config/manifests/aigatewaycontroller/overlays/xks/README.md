# xKS Overlay for ai-gateway-controller

Deploys ai-gateway-controller on non-OpenShift Kubernetes clusters —
Amazon EKS, Google GKE, Azure AKS, vanilla Kubernetes. It inherits
[`config/self/default`](../../default) and removes its OpenShift-specific
resources.

## Prerequisites

- **cert-manager** — for certificate management
  ([official install](https://cert-manager.io/docs/installation/))
- **A CA issuer** — provided by the operator, Helm chart, or installer. The
  metrics certificate requests it through the `ISSUER_REF_*` keys in
  `params.env`. For kind/CI validation, a bootstrap chain fixture exists at
  [`test/xks-env/cert-manager`](../../../test/xks-env/cert-manager).
- **MaaS CRDs** (`maas.opendatahub.io`, `inference.opendatahub.io`) — the
  controller requires them at startup; apply them from maas-controller's
  `deployment/base/maas-controller/crd/bases`
- **Gateway API CRDs** — the controller watches HTTPRoutes
- **A Gateway** — tenant reconciliation waits until the Gateway named by
  the owning AITenant's `status.gatewayRef` exists; create it (with the
  Kuadrant setup below) before expecting tenants to become ready
- **Istio, with the Kuadrant gateway setup** — the default Praxis backend
  reconciles Istio resources (including EnvoyFilter) for each tenant, and
  its payload-processing filters anchor on the Kuadrant WasmPlugin filter
  in the gateway; without Kuadrant, payload processing is not inserted

## Installation

```bash
# 1. A CA issuer. For kind/CI validation, the test fixture chain:
kubectl create namespace cert-manager --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -k test/xks-env/cert-manager

# 2. The controller (the overlay sets namespace: opendatahub but does not
#    create the Namespace itself)
kubectl create namespace opendatahub --dry-run=client -o yaml | kubectl apply -f -
kustomize build config/self/overlays/xks | kubectl apply --server-side -f -
```

## What differs from the base

| Removed                                     | Why                                                              |
|---------------------------------------------|------------------------------------------------------------------|
| `rbac/ocp` ClusterRole + ClusterRoleBinding | OpenShift-only APIs do not exist on xKS; the controller tolerates their absence |
| ServiceMonitor + monitoring NetworkPolicy   | OpenShift cluster-monitoring specific                            |
| service-ca annotation on the metrics Service | cert-manager issues the certificate instead                      |

The base's `params.env` (images, namespace), labels and image replacements
are inherited; the overlay adds only the xKS-only `ISSUER_REF_*` keys in its
own `params.env`. Image bumps still only touch `config/self/default/params.env`.

## TLS Architecture

Metrics TLS comes from cert-manager, using the CA issuer configured
through the `ISSUER_REF_*` keys in `params.env` (default
`opendatahub-ca-issuer`). The test fixture chain under
[`test/xks-env/cert-manager`](../../../test/xks-env/cert-manager) looks
like this:

```
opendatahub-selfsigned-issuer (ClusterIssuer)
|-- opendatahub-ca (Certificate in cert-manager namespace)
    |-- opendatahub-ca-issuer (ClusterIssuer using the CA)
        |-- ai-gateway-controller-metrics (metrics endpoint certificate)
```

- `opendatahub-selfsigned-issuer`: bootstrap ClusterIssuer; replace with an
  issuer that can sign CA certificates (e.g., Vault) for production
- `opendatahub-ca`: CA certificate in the `cert-manager` namespace
- `opendatahub-ca-issuer`: ClusterIssuer that signs workload certificates

The metrics certificate ([`cert-manager/`](cert-manager/)) issues into the
same `ai-gateway-controller-metrics-tls` Secret the base Deployment mounts,
so secure HTTPS metrics stay available without OpenShift service-ca and
without a ServiceMonitor.

## Metrics access

The xKS NetworkPolicy (`networkpolicy.yaml`) admits TCP 8081 from any
source (kubelet probes are not a namespaced peer, so the policy restricts
the port, not the source) and nothing else. Nothing scrapes metrics by
default; to scrape the HTTPS endpoint (TCP 8443) from a pod, add an
ingress rule for that port first.

Reference overlay: https://github.com/opendatahub-io/kserve/tree/master/config/overlays/odh-xks
