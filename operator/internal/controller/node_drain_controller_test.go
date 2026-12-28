package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gameserverv1alpha1 "github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	"github.com/MirrorStudios/fallernetes-operator/operator/internal/utils"
)

var _ = Describe("Node drain controller", func() {
	const ns = "default"
	bg := context.Background()

	var recorder *FakeRecorder

	drainReconciler := func() *NodeDrainReconciler {
		return &NodeDrainReconciler{Client: k8sClient, APIReader: k8sClient, Recorder: recorder}
	}
	reconcileNode := func(name string) reconcile.Result {
		res, err := drainReconciler().Reconcile(bg, reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	reconcileFleet := func(name string) {
		r := &FleetReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: NewFakeRecorder()}
		_, err := r.Reconcile(bg, reconcile.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
	}

	createNode := func(name string, draining bool) {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if draining {
			node.Spec.Taints = []corev1.Taint{{Key: DrainingTaintKey, Value: "op-1", Effect: corev1.TaintEffectNoSchedule}}
		}
		Expect(k8sClient.Create(bg, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(bg, node) })
	}
	setDraining := func(name string, draining bool) {
		node := &corev1.Node{}
		Expect(k8sClient.Get(bg, types.NamespacedName{Name: name}, node)).To(Succeed())
		node.Spec.Taints = nil
		if draining {
			node.Spec.Taints = []corev1.Taint{{Key: DrainingTaintKey, Value: "op-1", Effect: corev1.TaintEffectNoSchedule}}
		}
		Expect(k8sClient.Update(bg, node)).To(Succeed())
	}

	getServer := func(name string) *gameserverv1alpha1.Server {
		s := &gameserverv1alpha1.Server{}
		Expect(k8sClient.Get(bg, types.NamespacedName{Name: name, Namespace: ns}, s)).To(Succeed())
		return s
	}

	// place stands in for the server controller and the scheduler: it gives the server its
	// finalizer, a pod on the node and the given phase.
	place := func(name, nodeName string, phase gameserverv1alpha1.ServerPhase) {
		server := getServer(name)
		if !controllerutil.ContainsFinalizer(server, ServerFinalizer) {
			controllerutil.AddFinalizer(server, ServerFinalizer)
			Expect(k8sClient.Update(bg, server)).To(Succeed())
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:            name + "-pod",
				Namespace:       ns,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(server, gameserverv1alpha1.GroupVersion.WithKind("Server"))},
			},
			Spec: corev1.PodSpec{NodeName: nodeName, Containers: defaultPodSpec().Containers},
		}
		Expect(k8sClient.Create(bg, pod)).To(Succeed())
		server.Status.Phase = phase
		Expect(k8sClient.Status().Update(bg, server)).To(Succeed())
	}
	setPhase := func(name string, phase gameserverv1alpha1.ServerPhase) {
		server := getServer(name)
		server.Status.Phase = phase
		Expect(k8sClient.Status().Update(bg, server)).To(Succeed())
	}

	cleanupNamespace := func() {
		servers := &gameserverv1alpha1.ServerList{}
		Expect(k8sClient.List(bg, servers, client.InNamespace(ns))).To(Succeed())
		for i := range servers.Items {
			clearFinalizers(&servers.Items[i])
			_ = k8sClient.Delete(bg, &servers.Items[i])
		}
		pods := &corev1.PodList{}
		Expect(k8sClient.List(bg, pods, client.InNamespace(ns))).To(Succeed())
		for i := range pods.Items {
			clearFinalizers(&pods.Items[i])
			_ = k8sClient.Delete(bg, &pods.Items[i])
		}
		fleets := &gameserverv1alpha1.FleetList{}
		Expect(k8sClient.List(bg, fleets, client.InNamespace(ns))).To(Succeed())
		for i := range fleets.Items {
			clearFinalizers(&fleets.Items[i])
			_ = k8sClient.Delete(bg, &fleets.Items[i])
			_ = k8sClient.Delete(bg, &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: fleets.Items[i].Name, Namespace: ns}})
		}
	}

	type fleetView struct {
		marked, deleting, active []gameserverv1alpha1.Server
	}
	viewFleet := func(name string) fleetView {
		fleet := &gameserverv1alpha1.Fleet{}
		Expect(k8sClient.Get(bg, types.NamespacedName{Name: name, Namespace: ns}, fleet)).To(Succeed())
		list, err := utils.GetServersForFleet(bg, k8sClient, fleet)
		Expect(err).NotTo(HaveOccurred())
		v := fleetView{}
		for _, s := range list.Items {
			switch {
			case s.DeletionTimestamp != nil:
				v.deleting = append(v.deleting, s)
			case s.IsDraining():
				v.marked = append(v.marked, s)
			default:
				v.active = append(v.active, s)
			}
		}
		return v
	}
	names := func(servers []gameserverv1alpha1.Server) []string {
		out := make([]string, 0, len(servers))
		for _, s := range servers {
			out = append(out, s.Name)
		}
		return out
	}

	// newFleetOn creates a Fleet whose servers all run Ready on the node and returns their names.
	newFleetOn := func(name, nodeName string, replicas int32) []string {
		Expect(k8sClient.Create(bg, makeFleet(name, ns, replicas))).To(Succeed())
		reconcileFleet(name) // finalizer
		reconcileFleet(name) // servers
		v := viewFleet(name)
		Expect(v.active).To(HaveLen(int(replicas)))
		for _, s := range v.active {
			place(s.Name, nodeName, gameserverv1alpha1.ServerPhaseReady)
		}
		return names(v.active)
	}

	BeforeEach(func() {
		recorder = NewFakeRecorder()
		DeferCleanup(cleanupNamespace)
	})

	Context("a Fleet with servers on a draining node", func() {
		const fleetName = "drain-fleet"
		var original []string

		BeforeEach(func() {
			createNode("drain-node-a", true)
			createNode("drain-node-b", false)
			original = newFleetOn(fleetName, "drain-node-a", 2)
		})

		It("marks one server, and the Fleet surges exactly one replacement", func() {
			res := reconcileNode("drain-node-a")
			Expect(res.RequeueAfter).To(Equal(drainRecheckInterval))
			Expect(viewFleet(fleetName).marked).To(HaveLen(1))

			reconcileNode("drain-node-a")
			Expect(viewFleet(fleetName).marked).To(HaveLen(1), "only one server per Fleet is marked at a time")

			reconcileFleet(fleetName)
			reconcileFleet(fleetName)
			v := viewFleet(fleetName)
			Expect(v.marked).To(HaveLen(1))
			Expect(v.active).To(HaveLen(2), "the marked server is replaced, not counted")
			Expect(v.deleting).To(BeEmpty())

			fleet := &gameserverv1alpha1.Fleet{}
			Expect(k8sClient.Get(bg, types.NamespacedName{Name: fleetName, Namespace: ns}, fleet)).To(Succeed())
			Expect(fleet.Status.Replicas).To(Equal(int32(2)))
			Expect(eventReasons(recorder)).To(ContainElements(string(utils.ReasonServerDrainStarted), string(utils.ReasonNodeDrainProgress)))
		})

		It("waits for the replacement to be ready before deleting the marked server", func() {
			reconcileNode("drain-node-a")
			reconcileFleet(fleetName)
			replacement := ""
			for _, s := range viewFleet(fleetName).active {
				if s.Name != original[0] && s.Name != original[1] {
					replacement = s.Name
				}
			}
			Expect(replacement).NotTo(BeEmpty())
			place(replacement, "drain-node-b", gameserverv1alpha1.ServerPhasePending)

			reconcileNode("drain-node-a")
			Expect(viewFleet(fleetName).deleting).To(BeEmpty())
			Expect(eventReasons(recorder)).To(ContainElement(string(utils.ReasonServerDrainWaiting)))

			setPhase(replacement, gameserverv1alpha1.ServerPhaseReady)
			reconcileNode("drain-node-a")
			v := viewFleet(fleetName)
			Expect(v.deleting).To(HaveLen(1))
			Expect(v.deleting[0].IsDraining()).To(BeTrue())
			Expect(eventReasons(recorder)).To(ContainElement(string(utils.ReasonServerDrainDeleting)))
		})

		It("never double-deletes: a shutting-down server stays out of the count and out of scale-down", func() {
			reconcileNode("drain-node-a")
			reconcileFleet(fleetName)
			for _, s := range viewFleet(fleetName).active {
				if s.Status.Phase == "" {
					place(s.Name, "drain-node-b", gameserverv1alpha1.ServerPhaseReady)
				}
			}
			reconcileNode("drain-node-a") // deletes the first marked server

			// The handshake is still running; the Fleet must not delete anything else.
			reconcileFleet(fleetName)
			v := viewFleet(fleetName)
			Expect(v.deleting).To(HaveLen(1))
			Expect(v.active).To(HaveLen(2))

			// The next server on the node is marked, and still only one replacement is created.
			reconcileNode("drain-node-a")
			reconcileFleet(fleetName)
			reconcileFleet(fleetName)
			v = viewFleet(fleetName)
			Expect(v.deleting).To(HaveLen(1))
			Expect(v.marked).To(HaveLen(1))
			Expect(v.active).To(HaveLen(2))
		})

		It("deletes through the shutdown handshake, which the game server still controls", func() {
			reconcileNode("drain-node-a")
			reconcileFleet(fleetName)
			for _, s := range viewFleet(fleetName).active {
				if s.Status.Phase == "" {
					place(s.Name, "drain-node-b", gameserverv1alpha1.ServerPhaseReady)
				}
			}
			reconcileNode("drain-node-a")
			deleting := viewFleet(fleetName).deleting
			Expect(deleting).To(HaveLen(1))
			key := types.NamespacedName{Name: deleting[0].Name, Namespace: ns}

			refusing := &ServerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: NewFakeRecorder(), DeletionAllowed: FakeDeletion{Allow: false}}
			res, err := refusing.Reconcile(bg, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).NotTo(BeZero())
			Expect(k8sClient.Get(bg, key, &gameserverv1alpha1.Server{})).To(Succeed(), "server stays until the game server allows deletion")

			allowing := &ServerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: NewFakeRecorder(), DeletionAllowed: FakeDeletion{Allow: true}}
			_, err = allowing.Reconcile(bg, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(apierrors.IsNotFound(k8sClient.Get(bg, key, &gameserverv1alpha1.Server{}))).To(BeTrue())
		})

		It("stops when the taint is removed, and the Fleet scales the surplus away", func() {
			reconcileNode("drain-node-a")
			reconcileFleet(fleetName)
			Expect(viewFleet(fleetName).marked).To(HaveLen(1))

			setDraining("drain-node-a", false)
			res := reconcileNode("drain-node-a")
			Expect(res.RequeueAfter).To(BeZero())
			v := viewFleet(fleetName)
			Expect(v.marked).To(BeEmpty())
			Expect(v.active).To(HaveLen(3))
			Expect(v.deleting).To(BeEmpty(), "servers that were waiting to move stay")
			Expect(eventReasons(recorder)).To(ContainElements(string(utils.ReasonServerDrainAborted), string(utils.ReasonNodeDrainAborted)))

			reconcileFleet(fleetName)
			v = viewFleet(fleetName)
			Expect(v.active).To(HaveLen(2), "the surplus is removed by the normal scale-down")
		})

		It("lets only one node at a time surge the same Fleet", func() {
			createNode("drain-node-c", true)
			// Move the second server's pod to node c.
			Expect(k8sClient.Delete(bg, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: original[1] + "-pod", Namespace: ns}})).To(Succeed())
			server := getServer(original[1])
			Expect(k8sClient.Create(bg, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: original[1] + "-pod-c", Namespace: ns,
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(server, gameserverv1alpha1.GroupVersion.WithKind("Server"))},
				},
				Spec: corev1.PodSpec{NodeName: "drain-node-c", Containers: defaultPodSpec().Containers},
			})).To(Succeed())

			reconcileNode("drain-node-a")
			reconcileNode("drain-node-c")
			v := viewFleet(fleetName)
			Expect(v.marked).To(HaveLen(1))
			Expect(v.marked[0].Name).To(Equal(original[0]))
		})
	})

	Context("a standalone server on a draining node", func() {
		It("is shut down through the handshake, since nothing would replace it", func() {
			createNode("drain-node-solo", true)
			Expect(k8sClient.Create(bg, makeServer("drain-solo", ns))).To(Succeed())
			place("drain-solo", "drain-node-solo", gameserverv1alpha1.ServerPhaseReady)

			Expect(reconcileNode("drain-node-solo").RequeueAfter).To(Equal(drainRecheckInterval))
			Expect(getServer("drain-solo").DeletionTimestamp).NotTo(BeNil())
			Expect(eventReasons(recorder)).To(ContainElement(string(utils.ReasonServerDrainDeleting)))
		})
	})

	Context("nodes without game servers", func() {
		It("reports a draining node with nothing left on it as drained", func() {
			createNode("drain-node-empty", true)
			Expect(reconcileNode("drain-node-empty").RequeueAfter).To(BeZero())
			Expect(eventReasons(recorder)).To(ContainElement(string(utils.ReasonNodeDrained)))
		})

		It("ignores a node that is not draining", func() {
			createNode("drain-node-idle", false)
			Expect(reconcileNode("drain-node-idle").RequeueAfter).To(BeZero())
			Expect(recorder.Events).To(BeEmpty())
		})

		It("unmarks servers of a node that was deleted", func() {
			Expect(k8sClient.Create(bg, makeServer("drain-gone", ns))).To(Succeed())
			server := getServer("drain-gone")
			server.Annotations = map[string]string{gameserverv1alpha1.DrainingNodeAnnotation: "drain-node-gone"}
			Expect(k8sClient.Update(bg, server)).To(Succeed())

			reconcileNode("drain-node-gone")
			Expect(getServer("drain-gone").IsDraining()).To(BeFalse())
		})
	})

	Context("event filter", func() {
		node := func(draining bool) *corev1.Node {
			n := &corev1.Node{}
			if draining {
				n.Spec.Taints = []corev1.Taint{{Key: DrainingTaintKey, Effect: corev1.TaintEffectNoSchedule}}
			}
			return n
		}

		It("reacts only when the drain taint is added or removed", func() {
			p := drainTaintChanged()
			Expect(p.Update(event.UpdateEvent{ObjectOld: node(false), ObjectNew: node(true)})).To(BeTrue())
			Expect(p.Update(event.UpdateEvent{ObjectOld: node(true), ObjectNew: node(false)})).To(BeTrue())
			Expect(p.Update(event.UpdateEvent{ObjectOld: node(true), ObjectNew: node(true)})).To(BeFalse())
			Expect(p.Update(event.UpdateEvent{ObjectOld: node(false), ObjectNew: node(false)})).To(BeFalse())
			Expect(p.Create(event.CreateEvent{Object: node(true)})).To(BeTrue())
		})
	})
})
