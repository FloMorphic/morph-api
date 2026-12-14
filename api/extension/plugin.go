package extensionControllers

import (
	"errors"
	"fmt"
	"strings"

	"github.com/FloMorphic/morph-api/env"
	"github.com/FloMorphic/morph-api/etc"
	"github.com/FloMorphic/morph-api/models"
	fuse "github.com/Inflowenger/inflow-fusion/inflow"
	InfraModels "github.com/Inflowenger/inflow-fusion/models"
	InfraSpaces "github.com/Inflowenger/inflow-fusion/spaces"
	"github.com/gofiber/fiber/v3"
	"github.com/nats-io/nkeys"
)

// pluginCred handles POST /extension/plugin/cred — mint a runtime credential for
// a plugin-backed node so its inflowv1 plugin can be run to serve the node's
// functionality. The builtin llm/mcp/cast nodes carry a hard-coded PluginID from
// the seed; the front end sends it here (via the "get credential" button on the
// settings page / builtin node) to obtain the credential + env for the plugin.
//
// Mirrors inspector-api's getPluginCred: it resolves the target account (the
// builtin-plugins account when SpaceId is empty), then mints an open (multi) or
// plugin-scoped (strict) user credential.
func (ctl *controller) pluginCred(c fiber.Ctx) error {
	var input models.CredRequest
	if err := c.Bind().Body(&input); err != nil {
		return etc.Fail(c, fiber.StatusBadRequest, "invalid credential request")
	}
	cred, err := mintCred(input)
	if err != nil {
		return credError(c, err)
	}
	dotenv := pluginEnvFile(input.PluginId, cred, input.Env)
	return etc.OK(c, fiber.Map{"env": dotenv, "cred": cred})
}

// errBadCredRequest marks a caller mistake (missing field / unknown access) so
// the handlers can answer 400 instead of 500 without inspecting strings.
var errBadCredRequest = errors.New("bad credential request")

// mintCred resolves the signing account and mints the credential described by
// the request. Split out of the handler because the installer endpoints mint the
// very same credential to bake into the env file they generate.
func mintCred(input models.CredRequest) (string, error) {
	input.PluginId = strings.TrimSpace(input.PluginId)
	input.Name = strings.TrimSpace(input.Name)
	if input.Access == "" {
		input.Access = models.StrictAccess
	}
	// strict credentials are scoped to a single plugin's subjects, so they need
	// a pluginId; open (multi) credentials are account-wide and only need a name.
	switch input.Access {
	case models.StrictAccess:
		if input.PluginId == "" {
			return "", fmt.Errorf("%w: pluginId is required", errBadCredRequest)
		}
		if input.Name == "" {
			input.Name = input.PluginId
		}
	case models.MultiPluginAccess:
		if input.Name == "" {
			return "", fmt.Errorf("%w: name is required", errBadCredRequest)
		}
	default:
		return "", fmt.Errorf("%w: access must be 'strict' or 'multi'", errBadCredRequest)
	}

	// Resolve the account whose seed signs the credential: the builtin-plugins
	// account by default, or an explicit space.
	var spaceSeed string
	if input.SpaceId == "" {
		acc, err := InfraSpaces.GetPluginBuiltinAccount()
		if err != nil {
			return "", err
		}
		spaceSeed = acc.Seed
	} else {
		acc, err := InfraSpaces.GetAccountById(input.SpaceId)
		if err != nil {
			return "", err
		}
		spaceSeed = acc.Seed
	}

	kp, err := nkeys.FromSeed([]byte(spaceSeed))
	if err != nil {
		return "", errors.New("invalid account keys")
	}
	pub, _ := kp.PublicKey()

	perm, err := credPermission(input, pub)
	if err != nil {
		return "", err
	}
	ucred, err := InfraSpaces.CreateUserCredential(spaceSeed, perm)
	if err != nil {
		return "", errors.New("error occurred in create access token")
	}
	return ucred.Base64Cred, nil
}

// credPermission builds the permission set the requested access level grants,
// against the account the credential will be signed on.
//
// Split out of mintCred because it is the one part of minting that needs no
// infra: the account lookup above does, so this is where the strict/open
// distinction can be tested.
func credPermission(input models.CredRequest, accountPub string) (InfraModels.UserCredGenInput, error) {
	// Open credentials leave Pub/Sub allow-lists empty, which NATS reads as
	// "allow all". Adding a single publish subject would flip that to
	// "allow ONLY that subject" — stripping the plugin of its ability to
	// respond on _INBOX.> and breaking every builtin node. So leave the open
	// credential untouched: it can already reach flomorphic.svc.>.
	//
	// It is also the only credential an open request can build: a multi request
	// carries no pluginId, and the strict permission needs one it can place in a
	// subject, so that builder must stay behind the strict branch rather than
	// run for both.
	if input.Access != models.StrictAccess {
		return InfraSpaces.PluginCredentialOpenPermission(input.Name, accountPub), nil
	}
	perm, err := InfraSpaces.PluginCredentialStrictPermission(input.Name, input.PluginId, accountPub)
	if err != nil {
		// An unusable pluginId is request input, not broken infra: it comes
		// straight off the body, so answer 400 rather than 500.
		return InfraModels.UserCredGenInput{}, fmt.Errorf("%w: %w", errBadCredRequest, err)
	}
	// Strict credentials enumerate their publish subjects, so the svc reach
	// (OC proxy / svc handlers) must be added explicitly alongside the plugin's
	// own subjects and _INBOX.>.
	perm.Pub.Allow.Add("flomorphic.svc.>")
	return perm, nil
}

// credError maps a mintCred failure to its HTTP status: a caller mistake is a
// 400, an unreachable/ misconfigured infra a 500.
func credError(c fiber.Ctx, err error) error {
	if errors.Is(err, errBadCredRequest) {
		return etc.Fail(c, fiber.StatusBadRequest, strings.TrimPrefix(err.Error(), errBadCredRequest.Error()+": "))
	}
	return etc.Fail(c, fiber.StatusInternalServerError, err.Error())
}

// pluginEnvFile renders the dotenv a plugin process reads: the three variables
// every inflowv1 SDK plugin needs, followed by whatever extra variables the
// extension declared (upstream API keys, endpoints, …).
//
// The three reserved keys are emitted exactly once, so a declared extra never
// duplicates them. INFRA_URL defaults to the published host:port from
// infraNatsURL (EXTERNAL_NATS_INFRA_HOST and EXTERNAL_NATS_INFRA_PORT). A
// declared INFRA_URL replaces that default — the row is what the operator
// edited in the add-plugin dialog. PLUGIN_ID and INFRA_CRED stay authoritative,
// so a declared value for either is ignored.
//
// install.go and install_ps.go both embed this string. A bash one-liner and a
// PowerShell one-liner for the same plugin write the same .env.inflow.
func pluginEnvFile(pluginID, cred string, extra []models.EnvVar) string {
	infraURL := infraNatsURL()
	for _, e := range extra {
		if strings.TrimSpace(e.Key) == "INFRA_URL" && strings.TrimSpace(e.Value) != "" {
			infraURL = e.Value
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "PLUGIN_ID=%s\n", pluginID)
	fmt.Fprintf(&b, "INFRA_URL=%s\n", infraURL)
	fmt.Fprintf(&b, "INFRA_CRED=%s\n", cred)

	reserved := map[string]bool{"PLUGIN_ID": true, "INFRA_URL": true, "INFRA_CRED": true}
	for _, e := range extra {
		key := strings.TrimSpace(e.Key)
		if key == "" || reserved[key] {
			continue
		}
		fmt.Fprintf(&b, "%s=%s\n", key, e.Value)
	}
	return b.String()
}

// infraNatsURL is the NATS endpoint written into a plugin's INFRA_URL when the
// caller did not supply one. The install-time host publish wins: that is the
// address a plugin outside inflow_net can dial. Otherwise it reports the
// address this API's builtin nodes use, then whatever the connected runtime
// dialled, then the compose default.
func infraNatsURL() string {
	if externalNatsConfigured() {
		return publicPluginInfraURL()
	}
	if u := env.GetInfraNatsUrl(); u != "" {
		return u
	}
	if backend := fuse.GetInflowBackend(); backend != nil {
		if u := strings.TrimSpace(backend.GetInfraNatsUrl()); u != "" {
			return u
		}
	}
	return "infra:4222"
}

// externalNatsConfigured reports whether the installer recorded a host publish
// for NATS. Either half is enough: a port without a host still changes the
// generated INFRA_URL off localhost:4222.
func externalNatsConfigured() bool {
	return env.GetExternalNatsInfraHost() != "" || env.GetExternalNatsInfraPort() != ""
}

// publicPluginInfraURL is the INFRA_URL written into a plugin dotenv when the
// row did not set one. It is host:port with no scheme. With nothing recorded
// it stays localhost:4222, which is what a plugin on this same machine dials
// when NATS is published on the default port.
func publicPluginInfraURL() string {
	host := sanitizeInfraHost(env.GetExternalNatsInfraHost())
	port := sanitizeInfraPort(env.GetExternalNatsInfraPort())
	if host == "" && port == "" {
		return "localhost:4222"
	}
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "4222"
	}
	return host + ":" + port
}

func sanitizeInfraHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" || strings.ContainsAny(h, " \t/\\") || strings.Contains(h, "://") || strings.Contains(h, ":") {
		return ""
	}
	return h
}

func sanitizeInfraPort(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	n := 0
	for _, c := range p {
		if c < '0' || c > '9' {
			return ""
		}
		n = n*10 + int(c-'0')
		if n > 65535 {
			return ""
		}
	}
	if n < 1 {
		return ""
	}
	return p
}
