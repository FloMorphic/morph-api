package licenseControllers

import (
	"encoding/base64"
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

type infraStatusPayload struct {
	LicenceID    string `json:"licenceId"`
	ClientID     string `json:"clientId"`
	Registered   bool   `json:"registered"`
	Cluster      string `json:"cluster"`
	IssueURL     string `json:"issueUrl"`
	RegisterPage string `json:"registerPage"`
}

type infraStatusEnvelope struct {
	Data infraStatusPayload `json:"data"`
}

type registerKeyBody struct {
	Key string `json:"key"`
}

type infraClaim struct {
	ClientID  string `json:"cId"`
	LicenceID string `json:"lcId"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Sign      struct {
		V string `json:"v"`
		S string `json:"s"`
	} `json:"sign"`
}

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

// status handles GET /license/status. It forwards infra's lcStatus fields the
// web app needs to build credit or registration links. An empty licenceId is a
// normal case when auto-issue could not reach the license server.
func (ctl *controller) status(c fiber.Ctx) error {
	payload, err := infraStatus(c)
	if err != nil {
		return etc.Fail(c, fiber.StatusBadGateway, err.Error())
	}
	return etc.OK(c, payload)
}

// register accepts a base64 licence key from the public OAuth flow and claims it
// on infra (POST /license/register).
func (ctl *controller) register(c fiber.Ctx) error {
	body := registerKeyBody{}
	if err := c.Bind().Body(&body); err != nil {
		return etc.Fail(c, fiber.StatusBadRequest, "invalid body")
	}
	key := strings.TrimSpace(body.Key)
	if key == "" {
		return etc.Fail(c, fiber.StatusBadRequest, "licence key is required")
	}
	raw, err := base64.RawStdEncoding.DecodeString(key)
	if err != nil {
		return etc.Fail(c, fiber.StatusBadRequest, "licence key is not valid base64")
	}
	claim := infraClaim{}
	if err := sonic.Unmarshal(raw, &claim); err != nil {
		return etc.Fail(c, fiber.StatusBadRequest, "licence key does not contain a valid claim")
	}
	if strings.TrimSpace(claim.ClientID) == "" || strings.TrimSpace(claim.LicenceID) == "" {
		return etc.Fail(c, fiber.StatusBadRequest, "licence key is missing client or licence id")
	}

	base := strings.TrimRight(strings.TrimSpace(env.GetInfraApiUrl()), "/")
	if base == "" {
		return etc.Fail(c, fiber.StatusServiceUnavailable, "infra api url is not configured")
	}
	backend := fuse.GetInflowBackend()
	if backend == nil {
		return etc.Fail(c, fiber.StatusServiceUnavailable, "inflow runtime is not connected")
	}
	resp, err := fusionetc.SendHttpPost(
		c.Context(),
		map[string]string{"Authorization": backend.GetBearerToken()},
		base+"/license/register",
		claim,
	)
	if err != nil {
		return etc.Fail(c, fiber.StatusBadGateway, fmt.Sprintf("infra register: %v", err))
	}
	if resp.Status() != http.StatusOK {
		msg := string(resp.Body())
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return etc.Fail(c, fiber.StatusBadRequest, fmt.Sprintf("infra register returned %d: %s", resp.Status(), msg))
	}
	var envelope struct {
		Data struct {
			ClientID  string `json:"clientId"`
			LicenceID string `json:"licenceId"`
		} `json:"data"`
	}
	if err := sonic.Unmarshal(resp.Body(), &envelope); err != nil {
		return etc.Fail(c, fiber.StatusBadGateway, "could not read infra register response")
	}
	return etc.OK(c, fiber.Map{
		"clientId":  strings.TrimSpace(envelope.Data.ClientID),
		"licenceId": strings.TrimSpace(envelope.Data.LicenceID),
	})
}

func infraStatus(c fiber.Ctx) (infraStatusPayload, error) {
	base := strings.TrimRight(strings.TrimSpace(env.GetInfraApiUrl()), "/")
	if base == "" {
		return infraStatusPayload{}, fmt.Errorf("infra api url is not configured")
	}
	backend := fuse.GetInflowBackend()
	if backend == nil {
		return infraStatusPayload{}, fmt.Errorf("inflow runtime is not connected")
	}
	resp, err := fusionetc.SendHttpGetRaw(
		c.Context(),
		map[string]string{"Authorization": backend.GetBearerToken()},
		base+"/license/status",
		5*time.Second,
	)
	if err != nil {
		return infraStatusPayload{}, fmt.Errorf("infra status: %w", err)
	}
	if resp.Status() != http.StatusOK && resp.Status() != http.StatusPaymentRequired {
		return infraStatusPayload{}, fmt.Errorf("infra status returned %d", resp.Status())
	}
	var out infraStatusEnvelope
	if err := sonic.Unmarshal(resp.Body(), &out); err != nil {
		return infraStatusPayload{}, fmt.Errorf("infra status: %w", err)
	}
	out.Data.LicenceID = strings.TrimSpace(out.Data.LicenceID)
	out.Data.ClientID = strings.TrimSpace(out.Data.ClientID)
	out.Data.Cluster = strings.TrimSpace(out.Data.Cluster)
	out.Data.IssueURL = strings.TrimSpace(out.Data.IssueURL)
	out.Data.RegisterPage = strings.TrimSpace(out.Data.RegisterPage)
	return out.Data, nil
}