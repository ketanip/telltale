package projects

import "github.com/ketanip/telltale/internal/platform/activity"

// Actor types and constructors now live in internal/platform/activity; these aliases keep existing callers
// working.
type (
	ActorType = activity.ActorType
	Actor     = activity.Actor
)

// Actor types.
const (
	ActorUser   = activity.ActorUser
	ActorAgent  = activity.ActorAgent
	ActorSystem = activity.ActorSystem
)

// UserActor, AgentActor and SystemActor build actors; see package activity.
var (
	UserActor   = activity.UserActor
	AgentActor  = activity.AgentActor
	SystemActor = activity.SystemActor
)
