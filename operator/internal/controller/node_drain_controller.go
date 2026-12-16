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

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	gameserverv1alpha1 "github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	"github.com/MirrorStudios/fallernetes-operator/operator/internal/utils"
)

// DrainingTaintKey is the taint fleetd puts on a node before maintenance. Any value or effect
// counts; fleetd uses the operation ID as the value.
const DrainingTaintKey = "fleet.falloria.dev/draining"

// drainRecheckInterval is how often a draining node is checked again while game servers remain
// on it. Replacements becoming ready and handshakes finishing are not watched directly.
const drainRecheckInterval = 10 * time.Second

// podNodeNameField indexes pods by the node they run on.
const podNodeNameField = "spec.nodeName"

// NodeDrainReconciler moves game servers off nodes that carry DrainingTaintKey.
//
// For each Fleet with servers on the node it marks one server at a time with
// DrainingNodeAnnotation. The Fleet stops counting the marked server and creates a
// replacement, which lands elsewhere because the node is tainted. Once the Fleet is back to its
// desired number of ready servers, the marked server is deleted through the normal shutdown
// handshake. Servers without a Fleet have nothing to replace them and are deleted directly.
type NodeDrainReconciler struct {
	client.Client
	// APIReader reads Servers uncached, so the mark written by the previous reconcile is always
	// seen and a Fleet never gets a second replacement in flight.
	APIReader client.Reader
	Recorder  record.EventRecorder
}

// +kubebuilder:rbac:groups=core,resources=nodes,verbs=get;list;watch

func (r *NodeDrainReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	node := &corev1.Node{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.abortDrain(ctx, req.Name, nil)
	}
	if !isDraining(node) {
		return ctrl.Result{}, r.abortDrain(ctx, node.Name, node)
	}
	return r.drain(ctx, node)
}

func isDraining(node *corev1.Node) bool {
	return slices.ContainsFunc(node.Spec.Taints, func(t corev1.Taint) bool { return t.Key == DrainingTaintKey })
}

// abortDrain unmarks servers that were waiting to leave the node. Servers already deleted keep
// going; any surplus replacement is removed by the Fleet's normal scale-down.
func (r *NodeDrainReconciler) abortDrain(ctx context.Context, nodeName string, node *corev1.Node) error {
	servers := &gameserverv1alpha1.ServerList{}
	if err := r.List(ctx, servers); err != nil {
		return err
	}
	unmarked := 0
	for i := range servers.Items {
		server := &servers.Items[i]
		if server.Annotations[gameserverv1alpha1.DrainingNodeAnnotation] != nodeName || server.DeletionTimestamp != nil {
			continue
		}
		patch := client.MergeFrom(server.DeepCopy())
		delete(server.Annotations, gameserverv1alpha1.DrainingNodeAnnotation)
		if err := r.Patch(ctx, server, patch); client.IgnoreNotFound(err) != nil {
			return err
		}
		r.Recorder.Eventf(server, corev1.EventTypeNormal, string(utils.ReasonServerDrainAborted),
			"Node %s is no longer draining; server stays", nodeName)
		unmarked++
	}
	if unmarked > 0 && node != nil {
		r.Recorder.Eventf(node, corev1.EventTypeNormal, string(utils.ReasonNodeDrainAborted),
			"Drain taint removed; %d game server(s) stay on the node", unmarked)
	}
	return nil
}

func (r *NodeDrainReconciler) drain(ctx context.Context, node *corev1.Node) (ctrl.Result, error) {
	servers, err := r.serversOnNode(ctx, node.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(servers) == 0 {
		r.Recorder.Event(node, corev1.EventTypeNormal, string(utils.ReasonNodeDrained), "No game servers left on the node")
		return ctrl.Result{}, nil
	}

	byFleet := map[types.NamespacedName][]types.NamespacedName{}
	for _, server := range servers {
		key := client.ObjectKeyFromObject(server)
		fleet := fleetOf(server)
		if fleet == "" {
			if err := r.drainStandalone(ctx, node, server); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		fleetKey := types.NamespacedName{Namespace: server.Namespace, Name: fleet}
		byFleet[fleetKey] = append(byFleet[fleetKey], key)
	}
	for fleetKey, onNode := range byFleet {
		if err := r.drainFleet(ctx, node, fleetKey, onNode); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: drainRecheckInterval}, nil
}

// serversOnNode returns the Servers whose pod runs on the node, plus Servers marked for the
// node whose pod has since gone elsewhere, so a mark is never left behind.
func (r *NodeDrainReconciler) serversOnNode(ctx context.Context, nodeName string) ([]*gameserverv1alpha1.Server, error) {
	keys := map[types.NamespacedName]bool{}

	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.MatchingFields{podNodeNameField: nodeName}); err != nil {
		return nil, err
	}
	for _, pod := range pods.Items {
		owner := metav1.GetControllerOf(&pod)
		if owner == nil || owner.Kind != "Server" || !strings.HasPrefix(owner.APIVersion, gameserverv1alpha1.GroupVersion.Group+"/") {
			continue
		}
		keys[types.NamespacedName{Namespace: pod.Namespace, Name: owner.Name}] = true
	}

	marked := &gameserverv1alpha1.ServerList{}
	if err := r.List(ctx, marked); err != nil {
		return nil, err
	}
	for _, s := range marked.Items {
		if s.Annotations[gameserverv1alpha1.DrainingNodeAnnotation] == nodeName {
			keys[client.ObjectKeyFromObject(&s)] = true
		}
	}

	servers := make([]*gameserverv1alpha1.Server, 0, len(keys))
	for key := range keys {
		server := &gameserverv1alpha1.Server{}
		if err := r.APIReader.Get(ctx, key, server); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// fleetOf returns the name of the Fleet controlling the server, or "" for a standalone server.
func fleetOf(server *gameserverv1alpha1.Server) string {
	owner := metav1.GetControllerOf(server)
	if owner == nil || owner.Kind != "Fleet" || !strings.HasPrefix(owner.APIVersion, gameserverv1alpha1.GroupVersion.Group+"/") {
		return ""
	}
	return owner.Name
}

// drainStandalone deletes a server no Fleet would recreate. Deletion still goes through the
// shutdown handshake, so the game server decides when it stops.
func (r *NodeDrainReconciler) drainStandalone(ctx context.Context, node *corev1.Node, server *gameserverv1alpha1.Server) error {
	if server.DeletionTimestamp != nil {
		return nil
	}
	if err := r.deleteServer(ctx, server); err != nil {
		return err
	}
	r.Recorder.Eventf(server, corev1.EventTypeNormal, string(utils.ReasonServerDrainDeleting),
		"Node %s is draining; server has no Fleet to replace it, shutting it down", node.Name)
	r.Recorder.Eventf(node, corev1.EventTypeNormal, string(utils.ReasonNodeDrainProgress),
		"Shutting down standalone server %s/%s", server.Namespace, server.Name)
	return nil
}

// drainFleet moves one of the fleet's servers off the node: it marks a server, or deletes the
// marked one once its replacement is ready. Only one server per Fleet is marked at a time, so a
// Fleet runs at most one replacement on top of its desired replicas.
func (r *NodeDrainReconciler) drainFleet(ctx context.Context, node *corev1.Node, fleetKey types.NamespacedName, onNode []types.NamespacedName) error {
	fleet := &gameserverv1alpha1.Fleet{}
	if err := r.Get(ctx, fleetKey, fleet); err != nil {
		return client.IgnoreNotFound(err)
	}
	if fleet.DeletionTimestamp != nil {
		// The Fleet is deleting all of its servers already.
		return nil
	}
	all, err := utils.GetServersForFleet(ctx, r.APIReader, fleet)
	if err != nil {
		return err
	}

	var inFlight *gameserverv1alpha1.Server
	var ready int32
	var candidates []*gameserverv1alpha1.Server
	for i := range all.Items {
		s := &all.Items[i]
		if s.DeletionTimestamp != nil {
			continue
		}
		switch {
		case s.IsDraining():
			inFlight = s
		case s.Status.Phase == gameserverv1alpha1.ServerPhaseReady:
			ready++
		}
		if !s.IsDraining() && slices.Contains(onNode, client.ObjectKeyFromObject(s)) {
			candidates = append(candidates, s)
		}
	}

	if inFlight == nil {
		if len(candidates) == 0 {
			return nil
		}
		slices.SortFunc(candidates, func(a, b *gameserverv1alpha1.Server) int { return strings.Compare(a.Name, b.Name) })
		return r.markServer(ctx, node, candidates[0])
	}

	if inFlight.Annotations[gameserverv1alpha1.DrainingNodeAnnotation] != node.Name {
		r.Recorder.Eventf(node, corev1.EventTypeNormal, string(utils.ReasonNodeDrainProgress),
			"Fleet %s is replacing server %s from another node first", fleet.Name, inFlight.Name)
		return nil
	}

	desired := fleet.Spec.Scaling.Replicas
	if ready < desired {
		r.Recorder.Eventf(inFlight, corev1.EventTypeNormal, string(utils.ReasonServerDrainWaiting),
			"Waiting for a replacement: %d/%d other servers of fleet %s are ready", ready, desired, fleet.Name)
		return nil
	}
	if err := r.deleteServer(ctx, inFlight); err != nil {
		return err
	}
	r.Recorder.Eventf(inFlight, corev1.EventTypeNormal, string(utils.ReasonServerDrainDeleting),
		"Replacement is ready; shutting down server to move it off node %s", node.Name)
	r.Recorder.Eventf(node, corev1.EventTypeNormal, string(utils.ReasonNodeDrainProgress),
		"Replacement for %s/%s is ready; shutting it down", inFlight.Namespace, inFlight.Name)
	return nil
}

func (r *NodeDrainReconciler) markServer(ctx context.Context, node *corev1.Node, server *gameserverv1alpha1.Server) error {
	patch := client.MergeFromWithOptions(server.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if server.Annotations == nil {
		server.Annotations = map[string]string{}
	}
	server.Annotations[gameserverv1alpha1.DrainingNodeAnnotation] = node.Name
	if err := r.Patch(ctx, server, patch); err != nil {
		return fmt.Errorf("failed to mark server %s as draining: %w", server.Name, err)
	}
	r.Recorder.Eventf(server, corev1.EventTypeNormal, string(utils.ReasonServerDrainStarted),
		"Node %s is draining; waiting for a replacement before shutting down", node.Name)
	r.Recorder.Eventf(node, corev1.EventTypeNormal, string(utils.ReasonNodeDrainProgress),
		"Replacing server %s/%s before shutting it down", server.Namespace, server.Name)
	return nil
}

// deleteServer starts the server's shutdown handshake. The UID precondition makes sure a
// server recreated under the same name is never deleted by mistake.
func (r *NodeDrainReconciler) deleteServer(ctx context.Context, server *gameserverv1alpha1.Server) error {
	err := r.Delete(ctx, server, client.Preconditions{UID: &server.UID})
	return client.IgnoreNotFound(err)
}

// SetupWithManager sets up the controller with the Manager. It runs a single worker so marks
// for one Fleet from different nodes are never decided concurrently.
func (r *NodeDrainReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &corev1.Pod{}, podNodeNameField,
		func(obj client.Object) []string {
			return []string{obj.(*corev1.Pod).Spec.NodeName}
		}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Node{}, builder.WithPredicates(drainTaintChanged())).
		Named("nodedrain").
		Complete(r)
}

// drainTaintChanged ignores node updates that do not add or remove the drain taint, such as
// status heartbeats.
func drainTaintChanged() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldNode, okOld := e.ObjectOld.(*corev1.Node)
			newNode, okNew := e.ObjectNew.(*corev1.Node)
			return okOld && okNew && isDraining(oldNode) != isDraining(newNode)
		},
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}
