package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gameserverv1alpha1 "github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	"github.com/MirrorStudios/fallernetes-operator/operator/internal/utils"
)

var _ = Describe("GameType Controller", func() {
	const ns = "default"

	newGameTypeReconciler := func() *GameTypeReconciler {
		return &GameTypeReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: NewFakeRecorder(),
		}
	}

	reconcileGameType := func(name string) error {
		_, err := newGameTypeReconciler().Reconcile(context.Background(), reconcile.Request{
			NamespacedName: types.NamespacedName{Name: name, Namespace: ns},
		})
		return err
	}

	fleetsForGameType := func(gameTypeName string) []gameserverv1alpha1.Fleet {
		list := &gameserverv1alpha1.FleetList{}
		_ = k8sClient.List(context.Background(), list,
			client.InNamespace(ns),
			client.MatchingLabels{"gametype": gameTypeName},
		)
		return list.Items
	}

	cleanupGameType := func(name string) {
		// Remove fleets first
		for _, f := range fleetsForGameType(name) {
			f := f
			clearFinalizers(&f)
			_ = k8sClient.Delete(context.Background(), &f)
		}
		gt := &gameserverv1alpha1.GameType{}
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, gt); err != nil {
			return
		}
		clearFinalizers(gt)
		_ = k8sClient.Delete(context.Background(), gt)
	}

	Context("Finalizer management", func() {
		const gtName = "gt-fin-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 0))).To(Succeed())
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("adds the gametype finalizer on first reconcile", func() {
			Expect(reconcileGameType(gtName)).To(Succeed())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Finalizers).To(ContainElement(TypeFinalizer))
		})
	})

	Context("Initial Fleet creation", func() {
		const gtName = "gt-fleet-label-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 2))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // adds finalizer
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("creates exactly one Fleet with the gametype label", func() {
			Expect(reconcileGameType(gtName)).To(Succeed())

			fleetList := &gameserverv1alpha1.FleetList{}
			Expect(k8sClient.List(context.Background(), fleetList,
				client.InNamespace(ns),
				client.MatchingLabels{"gametype": gtName},
			)).To(Succeed())
			Expect(fleetList.Items).To(HaveLen(1))
		})

		It("stores the Fleet name in the GameType status", func() {
			Expect(reconcileGameType(gtName)).To(Succeed()) // create fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // set status

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Status.ActiveFleetName).NotTo(BeEmpty())
		})
	})

	Context("Fleet creation", func() {
		const gtName = "gt-fleet-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 1))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // adds finalizer
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("creates a fleet for the gametype after reconcile", func() {
			Expect(reconcileGameType(gtName)).To(Succeed())

			Eventually(func() int {
				return len(fleetsForGameType(gtName))
			}).Should(BeNumerically(">=", 1))
		})

		It("labels the fleet with the gametype name", func() {
			Expect(reconcileGameType(gtName)).To(Succeed())

			fleets := fleetsForGameType(gtName)
			Expect(fleets).NotTo(BeEmpty())
			Expect(fleets[0].Labels).To(HaveKeyWithValue("gametype", gtName))
		})

		It("sets the gametype as the fleet owner", func() {
			Expect(reconcileGameType(gtName)).To(Succeed())

			fleets := fleetsForGameType(gtName)
			Expect(fleets).NotTo(BeEmpty())
			Expect(fleets[0].OwnerReferences).NotTo(BeEmpty())
			Expect(fleets[0].OwnerReferences[0].Name).To(Equal(gtName))
		})

		It("records the fleet name in the gametype status", func() {
			Expect(reconcileGameType(gtName)).To(Succeed()) // create fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // update status

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Status.ActiveFleetName).NotTo(BeEmpty())
		})
	})

	Context("Replica updates", func() {
		const gtName = "gt-replica-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 1))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // create fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // set status
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("updates the underlying fleet replicas when spec changes", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			gt.Spec.FleetSpec.Scaling.Replicas = 3
			Expect(k8sClient.Update(context.Background(), gt)).To(Succeed())

			Expect(reconcileGameType(gtName)).To(Succeed())

			fleets := fleetsForGameType(gtName)
			Expect(fleets).NotTo(BeEmpty())
			Expect(fleets[0].Spec.Scaling.Replicas).To(Equal(int32(3)))
		})
	})

	Context("Deletion handling", func() {
		const gtName = "gt-del-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 1))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // create fleet
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("deletes fleets and removes finalizer when gametype is deleted", func() {
			Expect(fleetsForGameType(gtName)).NotTo(BeEmpty())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			Expect(k8sClient.Delete(context.Background(), gt)).To(Succeed())

			Expect(reconcileGameType(gtName)).To(Succeed())

			Expect(fleetsForGameType(gtName)).To(BeEmpty())

			updated := &gameserverv1alpha1.GameType{}
			if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, updated); err == nil {
				Expect(updated.Finalizers).NotTo(ContainElement(TypeFinalizer))
			}
		})
	})

	Context("Status replica sync", func() {
		const gtName = "gt-status-replica-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 2))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // create fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // sync status
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("sets TotalFleets and ActiveFleetName after status sync", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Status.TotalFleets).To(Equal(int32(1)))
			Expect(gt.Status.ActiveFleetName).NotTo(BeEmpty())
		})

		It("fleet spec replicas are updated when gametype spec changes", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			gt.Spec.FleetSpec.Scaling.Replicas = 4
			Expect(k8sClient.Update(context.Background(), gt)).To(Succeed())

			Expect(reconcileGameType(gtName)).To(Succeed()) // propagate to fleet

			fleets := fleetsForGameType(gtName)
			Expect(fleets).NotTo(BeEmpty())
			Expect(fleets[0].Spec.Scaling.Replicas).To(Equal(int32(4)))
		})
	})

	Context("Idempotency", func() {
		const gtName = "gt-idempotent-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 1))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // create fleet
			Expect(fleetsForGameType(gtName)).To(HaveLen(1))
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("does not create a second Fleet when reconciled again with no spec change", func() {
			Expect(reconcileGameType(gtName)).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed())

			Expect(fleetsForGameType(gtName)).To(HaveLen(1))
		})
	})

	Context("Conditions", func() {
		const gtName = "gt-cond-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 2))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // adds finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // creates fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // syncs status and conditions
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("sets Ready=False when no replicas are ready", func() {
			// In envtest, pods never transition to Running, so ReadyReplicas remains 0.
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())

			cond := findCond(gt.Status.Conditions, gameserverv1alpha1.ConditionReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		})

		It("sets RollingUpdate=False when only one fleet exists", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())

			cond := findCond(gt.Status.Conditions, gameserverv1alpha1.ConditionRollingUpdate)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(gameserverv1alpha1.ReasonNoRollout))
		})

		It("sets RollingUpdate=True while two fleets coexist during a rolling update", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			patch := client.MergeFrom(gt.DeepCopy())
			gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = "game-server:v99"
			Expect(k8sClient.Patch(context.Background(), gt, patch)).To(Succeed())

			Expect(reconcileGameType(gtName)).To(Succeed()) // handleUpdating creates the second fleet
			// Second reconcile: syncGameTypeStatus sees both fleets and persists RollingUpdate=True,
			// then handleUpdating prunes the old fleet.
			Expect(reconcileGameType(gtName)).To(Succeed())

			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			cond := findCond(gt.Status.Conditions, gameserverv1alpha1.ConditionRollingUpdate)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal(gameserverv1alpha1.ReasonRolloutInProgress))
		})

		It("sets ObservedGeneration on every reconcile", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Status.ObservedGeneration).To(Equal(gt.Generation))
		})
	})

	Context("Events", func() {
		newRecordingReconciler := func() (*GameTypeReconciler, *FakeRecorder) {
			rec := NewFakeRecorder()
			return &GameTypeReconciler{
				Client:   k8sClient,
				Scheme:   k8sClient.Scheme(),
				Recorder: rec,
			}, rec
		}

		do := func(r *GameTypeReconciler, name string) {
			_, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: name, Namespace: ns},
			})
			Expect(err).NotTo(HaveOccurred())
		}

		It("emits GametypeFinalizerAdded on first reconcile", func() {
			const name = "gt-ev-fin-add"
			Expect(k8sClient.Create(context.Background(), makeGameType(name, ns, 1))).To(Succeed())
			defer cleanupGameType(name)

			r, rec := newRecordingReconciler()
			do(r, name)
			Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGametypeFinalizerAdded)))
		})

		It("emits GametypeFleetCreated when the initial fleet is created", func() {
			const name = "gt-ev-fleet-create"
			Expect(k8sClient.Create(context.Background(), makeGameType(name, ns, 1))).To(Succeed())
			defer cleanupGameType(name)

			Expect(reconcileGameType(name)).To(Succeed()) // finalizer

			r, rec := newRecordingReconciler()
			do(r, name)
			Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGametypeFleetCreated)))
		})

		It("emits GametypeRollingUpdateStarted when a spec change triggers a new fleet", func() {
			const name = "gt-ev-roll-start"
			Expect(k8sClient.Create(context.Background(), makeGameType(name, ns, 1))).To(Succeed())
			defer cleanupGameType(name)

			Expect(reconcileGameType(name)).To(Succeed()) // finalizer
			Expect(reconcileGameType(name)).To(Succeed()) // create fleet
			Expect(reconcileGameType(name)).To(Succeed()) // sync status

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, gt)).To(Succeed())
			patch := client.MergeFrom(gt.DeepCopy())
			gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = "game-server:v2"
			Expect(k8sClient.Patch(context.Background(), gt, patch)).To(Succeed())

			r, rec := newRecordingReconciler()
			do(r, name)
			Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGametypeRollingUpdateStarted)))
		})

		It("emits GametypeRollingUpdateComplete when the old fleet is pruned", func() {
			const name = "gt-ev-roll-done"
			Expect(k8sClient.Create(context.Background(), makeGameType(name, ns, 1))).To(Succeed())
			defer cleanupGameType(name)

			Expect(reconcileGameType(name)).To(Succeed()) // finalizer
			Expect(reconcileGameType(name)).To(Succeed()) // create fleet
			Expect(reconcileGameType(name)).To(Succeed()) // sync status

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, gt)).To(Succeed())
			patch := client.MergeFrom(gt.DeepCopy())
			gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = "game-server:v2"
			Expect(k8sClient.Patch(context.Background(), gt, patch)).To(Succeed())

			Expect(reconcileGameType(name)).To(Succeed()) // creates new fleet (now 2 exist)
			Expect(fleetsForGameType(name)).To(HaveLen(2))

			// This reconcile: syncGameTypeStatus sees 2 fleets → handleUpdating deletes old fleet
			r, rec := newRecordingReconciler()
			do(r, name)
			Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGametypeRollingUpdateComplete)))
		})

		It("emits GametypeFinalizerRemoved when the gametype is deleted", func() {
			const name = "gt-ev-fin-rem"
			Expect(k8sClient.Create(context.Background(), makeGameType(name, ns, 1))).To(Succeed())
			defer cleanupGameType(name)

			Expect(reconcileGameType(name)).To(Succeed()) // finalizer
			Expect(reconcileGameType(name)).To(Succeed()) // create fleet

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, gt)).To(Succeed())
			Expect(k8sClient.Delete(context.Background(), gt)).To(Succeed())

			r, rec := newRecordingReconciler()
			do(r, name)
			Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGametypeFinalizerRemoved)))
		})
	})

	Context("Rolling update on pod spec change", func() {
		const gtName = "gt-rolling-test"

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 1))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // adds finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // create initial fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // set status
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("creates a second Fleet when the pod image changes", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			patch := client.MergeFrom(gt.DeepCopy())
			gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = "game-server:v2"
			Expect(k8sClient.Patch(context.Background(), gt, patch)).To(Succeed())

			Expect(reconcileGameType(gtName)).To(Succeed())

			fleetList := &gameserverv1alpha1.FleetList{}
			Expect(k8sClient.List(context.Background(), fleetList,
				client.InNamespace(ns),
				client.MatchingLabels{"gametype": gtName},
			)).To(Succeed())
			Expect(fleetList.Items).To(HaveLen(2), "expected old + new Fleet to coexist mid-rollout")
		})

		It("prunes the old Fleet after the new one is active", func() {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			patch := client.MergeFrom(gt.DeepCopy())
			gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = "game-server:v2"
			Expect(k8sClient.Patch(context.Background(), gt, patch)).To(Succeed())

			Expect(reconcileGameType(gtName)).To(Succeed()) // create new fleet
			Expect(reconcileGameType(gtName)).To(Succeed()) // prune old fleet

			fleetList := &gameserverv1alpha1.FleetList{}
			Expect(k8sClient.List(context.Background(), fleetList,
				client.InNamespace(ns),
				client.MatchingLabels{"gametype": gtName},
			)).To(Succeed())
			Expect(fleetList.Items).To(HaveLen(1))
			Expect(fleetList.Items[0].Spec.ServerSpec.Pod.Containers[0].Image).To(Equal("game-server:v2"))
		})
	})

	Context("Replica updates during a rolling update", func() {
		const gtName = "gt-rolling-replicas-test"
		const oldImage = "test-game:latest"
		const newImage = "game-server:v2"
		var oldFleetName string

		patchGameType := func(mutate func(*gameserverv1alpha1.GameType)) {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gtName, Namespace: ns}, gt)).To(Succeed())
			patch := client.MergeFrom(gt.DeepCopy())
			mutate(gt)
			Expect(k8sClient.Patch(context.Background(), gt, patch)).To(Succeed())
		}

		setReplicas := func(replicas int32) {
			patchGameType(func(gt *gameserverv1alpha1.GameType) { gt.Spec.FleetSpec.Scaling.Replicas = replicas })
		}

		replicasByImage := func() map[string]int32 {
			replicas := map[string]int32{}
			for _, f := range fleetsForGameType(gtName) {
				replicas[f.Spec.ServerSpec.Pod.Containers[0].Image] = f.Spec.Scaling.Replicas
			}
			return replicas
		}

		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gtName, ns, 2))).To(Succeed())
			Expect(reconcileGameType(gtName)).To(Succeed()) // adds finalizer
			Expect(reconcileGameType(gtName)).To(Succeed()) // creates initial fleet

			fleets := fleetsForGameType(gtName)
			Expect(fleets).To(HaveLen(1))
			oldFleetName = fleets[0].Name
			// The Fleet finalizer keeps the old fleet around after deletion, as draining does.
			fleetReconciler := &FleetReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: NewFakeRecorder()}
			_, err := fleetReconciler.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: oldFleetName, Namespace: ns},
			})
			Expect(err).NotTo(HaveOccurred())

			patchGameType(func(gt *gameserverv1alpha1.GameType) {
				gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = newImage
			})
			Expect(reconcileGameType(gtName)).To(Succeed()) // creates new fleet
		})

		AfterEach(func() { cleanupGameType(gtName) })

		It("resizes the new fleet while the old fleet is still terminating", func() {
			Expect(reconcileGameType(gtName)).To(Succeed()) // deletes old fleet

			old := &gameserverv1alpha1.Fleet{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: oldFleetName, Namespace: ns}, old)).To(Succeed())
			Expect(old.DeletionTimestamp).NotTo(BeNil())

			for _, replicas := range []int32{5, 1} {
				setReplicas(replicas)
				Expect(reconcileGameType(gtName)).To(Succeed())
				Expect(replicasByImage()).To(Equal(map[string]int32{oldImage: 2, newImage: replicas}))
			}
		})

		liveFleetsByImage := func() map[string]int32 {
			replicas := map[string]int32{}
			for _, f := range fleetsForGameType(gtName) {
				if f.DeletionTimestamp == nil {
					replicas[f.Spec.ServerSpec.Pod.Containers[0].Image] = f.Spec.Scaling.Replicas
				}
			}
			return replicas
		}

		DescribeTable("replaces the new fleet when the pod spec changes while the old fleet is still terminating",
			func(image string) {
				Expect(reconcileGameType(gtName)).To(Succeed()) // deletes old fleet

				patchGameType(func(gt *gameserverv1alpha1.GameType) {
					gt.Spec.FleetSpec.ServerSpec.Pod.Containers[0].Image = image
				})
				Expect(reconcileGameType(gtName)).To(Succeed()) // creates replacement
				Expect(liveFleetsByImage()).To(Equal(map[string]int32{newImage: 2, image: 2}))

				Expect(reconcileGameType(gtName)).To(Succeed()) // deletes the superseded fleet
				Expect(liveFleetsByImage()).To(Equal(map[string]int32{image: 2}))
			},
			Entry("rolling back", oldImage),
			Entry("moving on to a third version", "game-server:v3"),
		)

		It("resizes only the new fleet before the old fleet is deleted", func() {
			setReplicas(5)
			Expect(reconcileGameType(gtName)).To(Succeed())

			Expect(replicasByImage()).To(Equal(map[string]int32{oldImage: 2, newImage: 5}))
		})
	})
})
