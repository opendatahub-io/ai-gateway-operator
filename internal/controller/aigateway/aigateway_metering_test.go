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
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opendatahub-io/ai-gateway-operator/pkg/controller/status"
	"github.com/opendatahub-io/opendatahub-operator/v2/pkg/controller/conditions"
	odhtypes "github.com/opendatahub-io/opendatahub-operator/v2/pkg/controller/types"
)

// A metering-only installation must derive aggregate availability from the
// MeteringReady condition reportSubModuleStatus already published, not from a
// second read of the Deployment: a rollout between the reads would otherwise
// publish MeteringReady=False next to DeploymentsAvailable=True. The nil
// client proves no second read happens.
func TestOverWriteConditionMeteringOnlyReusesMeteringReady(t *testing.T) {
	g := NewWithT(t)

	m := newTestModule(t)
	obj := newTestAIGateway()
	obj.Spec.Metering.ManagementState = managedState
	rr := newReadinessRR(obj)

	rr.Conditions.MarkTrue(status.ConditionMeteringReady,
		conditions.WithReason(status.SubModuleReadyReason), conditions.WithMessage("metering is available"))

	g.Expect(m.overWriteCondition(context.Background(), rr)).To(Succeed())
	g.Expect(rr.Conditions.GetCondition(status.ConditionDeploymentsAvailable).Status).
		To(Equal(metav1.ConditionTrue))

	// And the inverse: an unavailable metering deployment keeps the aggregate
	// unavailable even though the client cannot be read.
	rr.Conditions.MarkFalse(status.ConditionMeteringReady,
		conditions.WithReason(status.SubModuleNotReadyReason), conditions.WithMessage("metering is unavailable"))
	rr.Conditions.MarkTrue(status.ConditionDeploymentsAvailable)
	g.Expect(m.overWriteCondition(context.Background(), rr)).To(Succeed())
	g.Expect(rr.Conditions.GetCondition(status.ConditionDeploymentsAvailable).Status).
		To(Equal(metav1.ConditionFalse))
}

// Metering is opt-in and off the data path: sharing the AIGateway with managed
// MaaS, an unavailable metering deployment must not gate the aggregate
// DeploymentsAvailable — only its own MeteringReady condition. The aggregate
// stays owned by the deployments action.
func TestReportSubModuleStatus_MeteringUnreadyDoesNotGateAggregate(t *testing.T) {
	g := NewWithT(t)

	m := newTestModuleWithNamespace(t, "opendatahub")
	obj := newTestAIGateway()
	obj.Spec.ModelsAsAService.ManagementState = managedState
	obj.Spec.Metering.ManagementState = managedState
	// MaaS deployments ready; the metering Deployment is absent.
	rr := newSubModuleRR(t, obj,
		readyDeploy(maasControllerDeploymentName, "opendatahub"),
		readyDeploy(aiGatewayControllerDeploymentName, "opendatahub"),
	)

	g.Expect(m.reportSubModuleStatus(context.Background(), rr)).To(Succeed())

	g.Expect(rr.Conditions.GetCondition(status.ConditionModelsAsAServiceReady).Status).
		To(Equal(metav1.ConditionTrue))
	mr := rr.Conditions.GetCondition(status.ConditionMeteringReady)
	g.Expect(mr).NotTo(BeNil())
	g.Expect(mr.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(mr.Reason).To(Equal(status.SubModuleNotReadyReason))
	// The manager pre-creates the dependent with an empty status: metering must
	// not have marked it False.
	da := rr.Conditions.GetCondition(status.ConditionDeploymentsAvailable)
	g.Expect(da).NotTo(BeNil())
	g.Expect(da.Status).NotTo(Equal(metav1.ConditionFalse))
}

// With no pinned metering resources (Metering Removed) the action must not
// create or relabel a namespace.
func TestSetMeteringNamespaceSkipsWithoutMeteringResources(t *testing.T) {
	g := NewWithT(t)

	m := newTestModule(t)
	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).Build()
	rr := &odhtypes.ReconciliationRequest{
		Instance:   newTestAIGateway(),
		Client:     cli,
		Conditions: newReadinessRR(newTestAIGateway()).Conditions,
	}

	g.Expect(m.setMeteringNamespace(context.Background(), rr)).To(Succeed())

	ns := &corev1.Namespace{}
	err := cli.Get(context.Background(), client.ObjectKey{Name: deriveInfrastructureNamespace(m.cfg.ApplicationsNamespace)}, ns)
	g.Expect(k8serr.IsNotFound(err)).To(BeTrue())
}

// A custom applications namespace makes the infrastructure namespace the same
// object: it must keep its existing ownership labels.
func TestSetMeteringNamespaceKeepsApplicationNamespaceLabels(t *testing.T) {
	g := NewWithT(t)

	m := newTestModuleWithNamespace(t, "custom-ns")
	existing := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "custom-ns",
			Labels: map[string]string{"app.kubernetes.io/part-of": "application"},
		},
	}
	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(existing).Build()
	resource := unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":      meteringServiceDeploymentName,
			"namespace": "custom-ns",
			"labels":    map[string]any{"app.kubernetes.io/name": meteringServiceDeploymentName},
		},
	}}
	rr := &odhtypes.ReconciliationRequest{
		Instance:   newTestAIGateway(),
		Client:     cli,
		Resources:  []unstructured.Unstructured{resource},
		Conditions: newReadinessRR(newTestAIGateway()).Conditions,
	}

	g.Expect(m.setMeteringNamespace(context.Background(), rr)).To(Succeed())

	ns := &corev1.Namespace{}
	g.Expect(cli.Get(context.Background(), client.ObjectKey{Name: "custom-ns"}, ns)).To(Succeed())
	g.Expect(ns.Labels).To(HaveKeyWithValue("app.kubernetes.io/part-of", "application"))
	g.Expect(ns.Labels).NotTo(HaveKey("opendatahub.io/generated-namespace"))
}
