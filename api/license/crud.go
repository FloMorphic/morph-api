package licenseControllers

import (
	"github.com/FloMorphic/morph-api/etc"
	fuse "github.com/Inflowenger/inflow-fusion/inflow"
	"github.com/gofiber/fiber/v3"
)

type controller struct{}

// gate handles GET /license/gate — whether infra is currently handing out
// process engines. The SDK keeps this fresh from infra's HTTP resource list and
// from license notices on the builtin inflow account, so this is a local read
// with no round trip to infra per request.
func (ctl *controller) gate(c fiber.Ctx) error {
	backend := fuse.GetInflowBackend()
	if backend == nil {
		return etc.Fail(c, fiber.StatusServiceUnavailable, "inflow runtime is not connected")
	}
	return etc.OK(c, backend.LicenseGate())
}

// notice handles GET /license/notice — the most recent license notice the SDK
// has heard, or null when none has arrived. Unmetered FloMorphic installs
// normally stay at null forever.
func (ctl *controller) notice(c fiber.Ctx) error {
	backend := fuse.GetInflowBackend()
	if backend == nil {
		return etc.Fail(c, fiber.StatusServiceUnavailable, "inflow runtime is not connected")
	}
	return etc.OK(c, backend.LastLicenseNotice())
}