// Guard for the RBAC this operator grants ai-gateway-controller.
//
// The operator applies the vendored ai-gateway-controller ClusterRole, so it
// must hold every permission in it (Kubernetes rejects granting what the
// granter does not hold, and the operator has no escalate verb). The vendored
// role is refreshed by make get-manifests while the operator role comes from
// kubebuilder markers, so the two can drift; this test fails CI when they do.
// The exact rules themselves are pinned on the controller side
// (ai-gateway-controller's envtest permission matrix).
//
// NOTE: this test deliberately lives OUTSIDE config/manifests/aigatewaycontroller
// — that directory is wiped and re-copied by make get-manifests.
package manifests_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

func readClusterRole(t *testing.T, path string) rbacv1.ClusterRole {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal(raw, &role); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	if role.Kind != "ClusterRole" || len(role.Rules) == 0 {
		t.Fatalf("%s is not a ClusterRole with rules", path)
	}
	return role
}

func operatorRole(t *testing.T) rbacv1.ClusterRole {
	return readClusterRole(t, filepath.Join("..", "..", "config", "rbac", "role.yaml"))
}

func aigcRole(t *testing.T) rbacv1.ClusterRole {
	return readClusterRole(t, filepath.Join("..", "..", "config", "manifests", "aigatewaycontroller", "rbac", "clusterrole.yaml"))
}

func matches(values []string, want string) bool {
	return slices.Contains(values, "*") || slices.Contains(values, want)
}

// covers reports whether rules allow verb on group/resource (optionally a
// named object), the way RBAC evaluates them: an unscoped rule covers every
// name, a resourceNames rule only the listed ones.
func covers(rules []rbacv1.PolicyRule, group, resource, verb, name string) bool {
	for _, rule := range rules {
		if !matches(rule.APIGroups, group) || !matches(rule.Resources, resource) || !matches(rule.Verbs, verb) {
			continue
		}
		if len(rule.ResourceNames) == 0 || (name != "" && slices.Contains(rule.ResourceNames, name)) {
			return true
		}
	}
	return false
}

func TestOperatorHoldsEveryAIGatewayControllerPermission(t *testing.T) {
	operator := operatorRole(t).Rules
	for _, rule := range aigcRole(t).Rules {
		if len(rule.NonResourceURLs) > 0 {
			continue
		}
		names := rule.ResourceNames
		if len(names) == 0 {
			names = []string{""}
		}
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				for _, verb := range rule.Verbs {
					for _, name := range names {
						if !covers(operator, group, resource, verb, name) {
							t.Errorf("operator role does not hold %s %s.%s (resourceName %q) that it grants ai-gateway-controller",
								verb, resource, group, name)
						}
					}
				}
			}
		}
	}
}
