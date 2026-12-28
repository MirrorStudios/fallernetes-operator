package v1alpha1

// DrainingNodeAnnotation marks a Server that is being moved off a draining node; its value is
// the node's name. A marked Server no longer counts toward its Fleet's replicas, so the Fleet
// creates a replacement before the marked Server is deleted.
const DrainingNodeAnnotation = "gameserver.falloria.com/draining-node"

// IsDraining reports whether the Server has been marked to move off a draining node.
func (s *Server) IsDraining() bool {
	_, ok := s.Annotations[DrainingNodeAnnotation]
	return ok
}
