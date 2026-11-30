// Package api wires the HTTP layer. RegisterAll mounts each entity's route
// group (one folder per entity, mirroring inspector-api) onto the Fiber app and
// injects the repository.Store the controllers persist through.
package api

import (
	connectControllers "github.com/FloMorphic/morph-api/api/connect"
	contextControllers "github.com/FloMorphic/morph-api/api/context"
	databaseControllers "github.com/FloMorphic/morph-api/api/database"
	designerControllers "github.com/FloMorphic/morph-api/api/designer"
	extensionControllers "github.com/FloMorphic/morph-api/api/extension"
	hitlControllers "github.com/FloMorphic/morph-api/api/hitl"
	licenseControllers "github.com/FloMorphic/morph-api/api/license"
	memoryControllers "github.com/FloMorphic/morph-api/api/memory"
	processControllers "github.com/FloMorphic/morph-api/api/process"
	promptControllers "github.com/FloMorphic/morph-api/api/prompt"
	resourceControllers "github.com/FloMorphic/morph-api/api/resource"
	settingsControllers "github.com/FloMorphic/morph-api/api/settings"
	triggerControllers "github.com/FloMorphic/morph-api/api/trigger"
	workflowControllers "github.com/FloMorphic/morph-api/api/workflow"
	"github.com/FloMorphic/morph-api/api/wslog"
	"github.com/FloMorphic/morph-api/env"
	"github.com/FloMorphic/morph-api/etc"
	"github.com/FloMorphic/morph-api/mcpserver"
	"github.com/FloMorphic/morph-api/models"
	"github.com/FloMorphic/morph-api/repository"
	"github.com/gofiber/fiber/v3"
	recoverer "github.com/gofiber/fiber/v3/middleware/recover"
)

// RegisterAll mounts every route group. The store is threaded to each
// controller so nothing in the HTTP layer depends on a concrete database.
func RegisterAll(app fiber.Router, store repository.Store) {
	app.Use(recoverer.New(recoverer.Config{
		PanicHandler: func(c fiber.Ctx, r any) error {
			return c.Status(fiber.StatusInternalServerError).JSON(models.Response{Error: r})
		},
	}))

	// Liveness probe, intentionally before any auth gate.
	app.Get("/health", func(c fiber.Ctx) error {
		return etc.OK(c, fiber.Map{"status": "ok"})
	})

	// Engine event stream for the log drawer. Mounted outside the CRUD gate
	// because a WebSocket upgrade cannot carry an Authorization header; wslog
	// applies its own equivalent gate when AuthEnabled, reading the bearer from
	// the handshake query string (see etc.HS256SocketKeyHandler). Unauthenticated
	// by default, like the CRUD groups.
	wslog.Register(app)

	// Public webhook ingress (/hooks/:slug). Mounted before the auth gate: its
	// callers are third parties authenticating with the hook's own credentials,
	// not an app bearer token.
	triggerControllers.RegisterIngress(app, store)

	// Optional HS256 bearer auth across the CRUD groups (off by default so the
	// web app works standalone).
	if env.AuthEnabled() {
		app.Use(etc.HS256SecKeyHandler())
	}

	workflowControllers.Register(app, store)
	contextControllers.Register(app, store)
	memoryControllers.Register(app, store)
	promptControllers.Register(app, store)
	hitlControllers.Register(app, store)
	settingsControllers.Register(app, store)
	resourceControllers.Register(app)
	licenseControllers.Register(app)
	processControllers.Register(app, store)
	extensionControllers.Register(app, store)
	triggerControllers.Register(app, store)
	designerControllers.Register(app, store)
	connectControllers.Register(app, store)
	// Persistence itself: which database this instance runs on, and moving it to
	// another one. Inside the gated section — it is an admin action.
	databaseControllers.Register(app, store)

	// Embedded MCP server (/mcp). Mounted last, inside the guarded section, so it
	// inherits the same optional bearer gate as the CRUD groups. Off with
	// MCP_ENABLED=false. Its runtime-touching tools (start/stop a run, close a
	// human task) only work when the inflow runtime is connected, exactly like
	// the REST endpoints they mirror.
	if env.MCPEnabled() {
		mcpserver.Register(app, store)
	}
}
