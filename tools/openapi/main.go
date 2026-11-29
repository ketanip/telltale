// Command openapi prints the OpenAPI 3.1 document of the management API (task 6.1) without a database, a
// config file or a network: it builds internal/api with services that are never called (registering an
// operation only needs their types) and asks huma for the document. `make gen` writes it to
// web/openapi.json, then Hey API generates web/src/api from it.
//
//	go run ./tools/openapi > web/openapi.json
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"

	"github.com/ketanip/telltale/internal/api"
	"github.com/ketanip/telltale/internal/modules/alerts"
	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/agentwork"
	"github.com/ketanip/telltale/internal/modules/errortracker/retention"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/monitors"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/modules/ops/activityview"
	"github.com/ketanip/telltale/internal/modules/projects"
	"github.com/ketanip/telltale/internal/modules/releases"
	"github.com/ketanip/telltale/internal/platform/config"
)

// stubs satisfy the interface dependencies; no operation runs, so no method is ever called.
type searcher struct{ search.Searcher }
type issueReader struct{ errortracker.IssueReader }

func main() {
	// The server url is a placeholder: the UI client uses relative URLs (same origin).
	cfg, err := config.Parse([]byte("url: http://localhost:7419\ndata_dir: ./data\n"))
	if err != nil {
		fail(err)
	}
	a, err := api.New(api.Deps{
		Config:   cfg,
		Version:  "dev",
		Identity: &identity.Service{},
		Tokens:   &tokens.Service{},
		Workflow: &workflow.Service{},
		Search:   searcher{},
		Issues:   issueReader{},
		Eraser:   &retention.Eraser{},
		Activity: &activityview.Service{},
		Projects: &projects.Repository{},
		// Every optional area is set so the document lists all operations.
		Notifications: &notifications.Service{},
		Alerts:        &alerts.Service{},
		Monitors:      &monitors.Service{},
		Releases:      &releases.Service{},
		Proposals:     &proposals.Service{},
		AgentWork:     &agentwork.Service{},
		AgentTriggers: &agentwork.Triggers{},
		DSN:           func(string, int64) (string, error) { return "", nil },
	})
	if err != nil {
		fail(err)
	}
	h := a.Mount(http.NewServeMux())
	b, err := json.MarshalIndent(h.OpenAPI(), "", "  ")
	if err != nil {
		fail(err)
	}
	fmt.Println(string(b))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "openapi:", err)
	os.Exit(1)
}
