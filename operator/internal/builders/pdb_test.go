package builders

import (
	"github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

var _ = Describe("GetDisruptionBudgetSpecForFleet", func() {
	port := 8080
	img := "sidecar:v1"

	const fleetName = "my-fleet"

	fleet := &v1alpha1.Fleet{
		ObjectMeta: metav1.ObjectMeta{Name: fleetName, Namespace: "game-ns"},
		Spec: v1alpha1.FleetSpec{
			ServerSpec: v1alpha1.ServerSpec{
				SidecarSettings: &v1alpha1.SidecarSettings{Port: &port, SidecarImage: &img},
			},
		},
	}

	selectorFor := func(f *v1alpha1.Fleet) labels.Selector {
		spec := GetDisruptionBudgetSpecForFleet(f)
		sel, err := metav1.LabelSelectorAsSelector(spec.Selector)
		Expect(err).NotTo(HaveOccurred())
		return sel
	}

	podLabelsFor := func(f *v1alpha1.Fleet, serverName string) labels.Set {
		server := CreateServerForFleet(*f.DeepCopy(), f.Namespace)
		server.Name = serverName
		return GetNewPod(server, f.Namespace).Labels
	}

	It("allows no voluntary disruptions", func() {
		spec := GetDisruptionBudgetSpecForFleet(fleet)
		Expect(spec.MaxUnavailable).NotTo(BeNil())
		Expect(spec.MaxUnavailable.IntValue()).To(Equal(0))
		Expect(spec.MinAvailable).To(BeNil())
	})

	It("selects pods built for the fleet's servers", func() {
		Expect(selectorFor(fleet).Matches(podLabelsFor(fleet, fleetName+"-abc"))).To(BeTrue())
	})

	It("does not select pods of another fleet", func() {
		other := fleet.DeepCopy()
		other.Name = "other-fleet"
		Expect(selectorFor(fleet).Matches(podLabelsFor(other, "other-fleet-abc"))).To(BeFalse())
	})

	It("does not select non-game-server pods that only carry the fleet label", func() {
		Expect(selectorFor(fleet).Matches(labels.Set{FleetLabel: fleetName})).To(BeFalse())
	})
})
