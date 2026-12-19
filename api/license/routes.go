// Package licenseControllers exposes infra's license gate and the last user
// notice the inflow-fusion SDK has cached — the same fields infra serves on
// GET /license/gate and GET /license/notice, but read locally so the web app can
// poll without talking to infra directly.
package licenseControllers

import (
	"github.com/gofiber/fiber/v3"
)

// Register mounts the /license route group.
func Register(api fiber.Router) {
	ctl := &controller{}

	g := api.Group("/license")
	g.Get("/gate", ctl.gate)
	g.Get("/notice", ctl.notice)
	// The licence id is not on the gate. It is the licenceId field of infra's
	// GET /license/status response (lcStatus).
	g.Get("/status", ctl.status)
	g.Post("/register", ctl.register)
}