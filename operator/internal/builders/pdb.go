package builders

import (
	"github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// GetDisruptionBudgetSpecForFleet returns a spec that refuses every eviction of the
// fleet's game-server pods. Game servers must only stop through the Server deletion
// handshake; the operator deletes pods directly, which a disruption budget does not block.
func GetDisruptionBudgetSpecForFleet(fleet *v1alpha1.Fleet) policyv1.PodDisruptionBudgetSpec {
	maxUnavailable := intstr.FromInt32(0)
	return policyv1.PodDisruptionBudgetSpec{
		MaxUnavailable: &maxUnavailable,
		Selector: &metav1.LabelSelector{
			// FleetLabel is the label the operator itself uses to find a fleet's servers.
			// Requiring "server" as well narrows the match to pods built by GetNewPod.
			MatchLabels: map[string]string{FleetLabel: fleet.Name},
			MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "server", Operator: metav1.LabelSelectorOpExists},
			},
		},
	}
}
