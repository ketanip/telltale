package api_test

import (
	"github.com/ketanip/telltale/internal/modules/releases"
	"github.com/ketanip/telltale/internal/platform/activity"
)

func systemActor() activity.Actor { return activity.SystemActor("test") }

func releaseInput(version string, projectID int64) releases.ReleaseInput {
	return releases.ReleaseInput{Version: version, ProjectIDs: []int64{projectID}}
}

func deployInput(version, environment string) releases.DeployInput {
	return releases.DeployInput{Version: version, Environment: environment}
}
