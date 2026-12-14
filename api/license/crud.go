package licenseControllers

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/FloMorphic/morph-api/env"
	"github.com/FloMorphic/morph-api/etc"
	fusionetc "github.com/Inflowenger/inflow-fusion/etc"
	fuse "github.com/Inflowenger/inflow-fusion/inflow"
	"github.com/bytedance/sonic"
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

// status handles GET /license/status. It calls infra's lcStatus
// (GET /license/status) and returns the licence id from that response. A 402
// from infra still carries the id — an expired plan is exactly when the credit
// page needs it — so that status is read rather than forwarded as a failure.
func (ctl *controller) status(c fiber.Ctx) error {
	id, err := licenceIDFromInfra(c)
	if err != nil {
		return etc.Fail(c, fiber.StatusBadGateway, err.Error())
	}
	if id == "" {
		return etc.Fail(c, fiber.StatusNotFound, "infra status did not include a licence id")
	}
	return etc.OK(c, fiber.Map{"licenceId": id})
}

type infraStatusEnvelope struct {
	Data struct {
		LicenceID string `json:"licenceId"`
	} `json:"data"`
}

func licenceIDFromInfra(c fiber.Ctx) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(env.GetInfraApiUrl()), "/")
	if base == "" {
		return "", fmt.Errorf("infra api url is not configured")
	}
	backend := fuse.GetInflowBackend()
	if backend == nil {
		return "", fmt.Errorf("inflow runtime is not connected")
	}
	resp, err := fusionetc.SendHttpGetRaw(
		c.Context(),
		map[string]string{"Authorization": backend.GetBearerToken()},
		base+"/license/status",
		5*time.Second,
	)
	if err != nil {
		return "", fmt.Errorf("infra status: %w", err)
	}
	if resp.Status() != http.StatusOK && resp.Status() != http.StatusPaymentRequired {
		return "", fmt.Errorf("infra status returned %d", resp.Status())
	}
	var out infraStatusEnvelope
	if err := sonic.Unmarshal(resp.Body(), &out); err != nil {
		return "", fmt.Errorf("infra status: %w", err)
	}
	return strings.TrimSpace(out.Data.LicenceID), nil
}