package builders

import (
	"math"

	"github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// GetDisruptionBudgetSpecForFleet returns a spec that refuses every eviction of the
// fleet's game-server pods. Game servers must only stop through the Server deletion
// handshake; the operator deletes pods directly, which a disruption budget does not block.
//
// It uses an integer minAvailable no fleet can reach rather than maxUnavailable: 0.
// Kubernetes only evaluates maxUnavailable (and percentages) for pods whose owner has a
// scale subresource, and game-server pods are owned by a Server, which has none. With an
// integer minAvailable the budget counts the matching pods directly, and disruptionsAllowed
// stays 0 however many pods exist, including during a surge.
func GetDisruptionBudgetSpecForFleet(fleet *v1alpha1.Fleet) policyv1.PodDisruptionBudgetSpec {
	minAvailable := intstr.FromInt32(math.MaxInt32)
	return policyv1.PodDisruptionBudgetSpec{
		MinAvailable: &minAvailable,
		Selector: &metav1.LabelSelector{
			// Requiring the server label narrows the match to pods built by GetNewPod. It is
			// the legacy key because pods created before ServerLabel existed only carry that one.
			MatchLabels: map[string]string{FleetLabel: fleet.Name},
			MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: LegacyServerLabel, Operator: metav1.LabelSelectorOpExists},
			},
		},
	}
}
