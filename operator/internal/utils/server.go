package utils

import (
	"context"

	"github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// GetServersForFleet lists all Server objects owned by the given fleet.
func GetServersForFleet(ctx context.Context, c client.Reader, fleet *v1alpha1.Fleet) (*v1alpha1.ServerList, error) {
	serverList := &v1alpha1.ServerList{}
	if err := c.List(ctx, serverList, client.InNamespace(fleet.Namespace), client.MatchingLabels{"fleet": fleet.Name}); err != nil {
		return nil, err
	}
	return serverList, nil
}

// GetReplicaServersForFleet lists the fleet's Servers that count toward its replicas. Servers
// marked as draining are left out: the fleet replaces them, and the drain controller deletes
// them, so the fleet must neither count nor scale them down.
func GetReplicaServersForFleet(ctx context.Context, c client.Reader, fleet *v1alpha1.Fleet) (*v1alpha1.ServerList, error) {
	all, err := GetServersForFleet(ctx, c, fleet)
	if err != nil {
		return nil, err
	}
	replicas := &v1alpha1.ServerList{}
	for _, s := range all.Items {
		if !s.IsDraining() {
			replicas.Items = append(replicas.Items, s)
		}
	}
	return replicas, nil
}
