package app

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ketanip/telltale/internal/modules/ingest/filters"
	"github.com/ketanip/telltale/internal/modules/projects"
	"github.com/ketanip/telltale/internal/platform/config"
)

// CLIActor is the actor of changes made by the ops commands. activity_log allows no `via` for system
// actors (D18 CHECKs), so the channel is carried in the actor name.
var CLIActor = projects.SystemActor("cli")

// CreatedProject is what CreateProject returns: the project, its default key and the key's DSN.
type CreatedProject struct {
	Project projects.Project
	Key     projects.Key
	DSN     string
}

// CreateProject is the temporary bootstrap behind `telltale project create` (until the management API,
// Phase 5). It opens the migrated database, creates the project with its default key (activity rows
// project.create and key.create, actor system "cli"), applies the default inbound filters
// (filters.DefaultConfig: browser extensions and web crawlers), and returns the DSN built from
// cfg.BaseURL(). name "" uses the slug.
func CreateProject(ctx context.Context, cfg *config.Config, slug, name, platform string) (CreatedProject, error) {
	d, err := OpenMigratedDB(ctx, cfg)
	if err != nil {
		return CreatedProject{}, err
	}
	defer func() { _ = d.Close() }()
	if name == "" {
		name = slug
	}
	repo := projects.NewRepository(d, nil)
	p, k, err := repo.CreateProject(ctx, CLIActor, slug, name, platform)
	if err != nil {
		return CreatedProject{}, err
	}
	// TODO(projects): CreateProject should store filters.DefaultConfig itself, in the same transaction.
	def, err := json.Marshal(filters.DefaultConfig())
	if err != nil {
		return CreatedProject{}, err
	}
	if err := repo.SetInboundFilters(ctx, CLIActor, p.ID, def); err != nil {
		return CreatedProject{}, errors.Join(errors.New("project created, but its default inbound filters were not saved"), err)
	}
	p.InboundFilters = def
	dsn, err := DSN(cfg, k.PublicKey, p.ID)
	if err != nil {
		return CreatedProject{}, err
	}
	return CreatedProject{Project: p, Key: k, DSN: dsn}, nil
}
