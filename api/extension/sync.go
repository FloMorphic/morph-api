package extensionControllers

import (
	"encoding/json"
	"strings"

	"github.com/FloMorphic/morph-api/etc"
	"github.com/FloMorphic/morph-api/models"
	InfraSpaces "github.com/Inflowenger/inflow-fusion/spaces"
	"github.com/gofiber/fiber/v3"
)

// Turning a running plugin into palette nodes.
//
// A plugin describes itself over inflowv1: `@intro` says who it is and what
// settings it needs before any action runs, `@actions` lists the methods it
// exposes — each with a title, an icon and the form its parameters are collected
// through. Neither is stored: the plugin is the only authority on what it can
// do, and it can be redeployed with a method added or dropped at any time.
//
// Sync is the one place that copies any of it into the database, and it does so
// by *reconciling*: a live action that already has a row keeps that row — same
// id, rewritten from the descriptor — and only an action with no row at all
// gets a new one. Rows left over, whose method and title the plugin no longer
// mentions, are deleted, which is what makes a removed method disappear from the
// palette instead of lingering as a node that no longer resolves.
//
// Reusing the row rather than replacing it keeps `extensionId` — which a saved
// node carries as its palette provenance — resolvable across a routine re-sync.
//
// That is hygiene, NOT a safety property, and the difference is worth being
// precise about because it is easy to read a re-sync as dangerous and build
// guards around a risk that does not exist. A node is a NATS subject:
// `inflow.cpu.<pluginId>.<action>`. A saved node carries `pluginId`, `action`,
// its `form` and its settings denormalized onto itself, and the runtime builds
// the subject from those — nothing in the execution path reads `extensionId`.
// So churning the action rows cannot break a flow: as long as something is
// listening on the subject, the node works.
//
// What makes that hold is the next line: the plugin's own registration row is
// never touched — it is the user's, not the plugin's — so the plugin id, and
// with it every subject a saved node calls, survives any number of syncs.
// Re-registering a plugin is therefore safe while its flows are running.
//
// The settings form from `@intro` is deliberately NOT stored. It is the shape of
// a settings profile, and profiles live under `/settings` keyed by plugin id;
// the web app reads the form live and writes a profile from it.

// syncActions handles POST /extension/id/:id/sync — re-read the plugin's live
// descriptors and rebuild its palette rows from them.
func (ctl *controller) syncActions(c fiber.Ctx) error {
	rec, err := ctl.repo.GetByID(c.Context(), c.Params("id"))
	if err != nil {
		return etc.FailFromRepo(c, err, "extension not found")
	}
	pluginID := strings.TrimSpace(rec.PluginID)
	if pluginID == "" {
		return etc.Fail(c, fiber.StatusBadRequest, "extension has no plugin id (not an inflowv1 plugin)")
	}
	if rec.Action != "" {
		return etc.Fail(c, fiber.StatusBadRequest, "this row is one plugin action — sync the plugin it belongs to")
	}

	// The action list is what a sync is for, and it comes from the live plugin.
	// A plugin that is not running does not answer, and that is a 502 rather
	// than an empty sync: wiping the palette because a process happens to be
	// down would be the wrong move.
	actionsRaw, err := InfraSpaces.DefaultPluginActions(pluginID)
	if err != nil {
		return etc.Fail(c, fiber.StatusBadGateway, "plugin did not answer @actions: "+err.Error())
	}
	var actions []models.PluginAction
	if err := json.Unmarshal(actionsRaw, &actions); err != nil {
		return etc.Fail(c, fiber.StatusBadGateway, "plugin sent an unreadable @actions: "+err.Error())
	}

	// `@intro` is a bonus, not a requirement: it only labels the result with the
	// plugin's name and version. It is fetched best-effort because a plugin may
	// legitimately not serve it — the SDK through v0.1.3 never answers it at all
	// (its handler marshals the Intro *method* rather than the intro field), so
	// insisting on it would make sync unusable against every plugin built on
	// those versions.
	var intro models.PluginIntro
	if introRaw, err := InfraSpaces.DefaultPluginIntro(pluginID); err == nil {
		_ = json.Unmarshal(introRaw, &intro)
	}

	existing, err := ctl.repo.ListPluginActions(c.Context(), pluginID)
	if err != nil {
		return etc.FailFromRepo(c, err, "extension not found")
	}
	index := newActionIndex(existing)

	added, updated := 0, 0
	for _, act := range actions {
		method := strings.TrimSpace(act.Method)
		if method == "" {
			continue // a nameless action has no subject to call; skip it
		}
		row := actionRow(rec, act, method)
		if match := index.claim(method, row.Name); match != nil {
			row.ID = match.ID // rewrite the row the workflows already point at
			updated++
		} else {
			added++
		}
		if err := ctl.repo.Upsert(c.Context(), &row); err != nil {
			return etc.FailFromRepo(c, err, "extension not found")
		}
	}

	// Whatever no live action claimed is a method the plugin dropped.
	removed := 0
	for _, stale := range index.unclaimed() {
		if err := ctl.repo.Delete(c.Context(), stale.ID); err != nil {
			return etc.FailFromRepo(c, err, "extension not found")
		}
		removed++
	}

	return etc.OK(c, models.SyncResult{
		Intro:    intro,
		Actions:  actions,
		Added:    added,
		Updated:  updated,
		Removed:  removed,
		PluginID: pluginID,
	})
}

// actionIndex matches the rows a plugin already has against the actions it now
// reports, so a sync updates in place instead of churning ids.
//
// Two keys, tried in that order: the method, which is the action's true identity
// and survives a retitling, and then the exact name, which catches an action
// whose method was renamed but which is still the same node to the user. Each
// row can be claimed once — the first action to match it takes it, and a second
// action naming the same row is treated as new rather than fighting over it.
type actionIndex struct {
	rows     []models.ExtensionRecord
	byMethod map[string]int
	byName   map[string]int
	claimed  map[int]bool
}

func newActionIndex(rows []models.ExtensionRecord) *actionIndex {
	idx := &actionIndex{
		rows:     rows,
		byMethod: make(map[string]int, len(rows)),
		byName:   make(map[string]int, len(rows)),
		claimed:  make(map[int]bool, len(rows)),
	}
	// Rows arrive oldest first, so the earliest row wins a duplicated key: it is
	// the one the canvas has had longest.
	for i, row := range rows {
		if key := strings.TrimSpace(row.Action); key != "" {
			if _, dup := idx.byMethod[key]; !dup {
				idx.byMethod[key] = i
			}
		}
		if key := strings.TrimSpace(row.Name); key != "" {
			if _, dup := idx.byName[key]; !dup {
				idx.byName[key] = i
			}
		}
	}
	return idx
}

// claim returns the row this action should overwrite, marking it taken, or nil
// when the action has no row yet.
func (idx *actionIndex) claim(method, name string) *models.ExtensionRecord {
	if i, ok := idx.byMethod[strings.TrimSpace(method)]; ok && !idx.claimed[i] {
		idx.claimed[i] = true
		return &idx.rows[i]
	}
	if i, ok := idx.byName[strings.TrimSpace(name)]; ok && !idx.claimed[i] {
		idx.claimed[i] = true
		return &idx.rows[i]
	}
	return nil
}

// unclaimed is every row no live action matched — the methods the plugin no
// longer exposes.
func (idx *actionIndex) unclaimed() []models.ExtensionRecord {
	var out []models.ExtensionRecord
	for i := range idx.rows {
		if !idx.claimed[i] {
			out = append(out, idx.rows[i])
		}
	}
	return out
}

// actionRow builds the palette row for one action of a plugin. It carries the
// plugin's identity (so the node compiles against the right plugin and shares
// its settings profile) and the action's own form, which is what the node's
// drawer renders — a node dropped from the palette is then self-contained,
// with no second round trip to the plugin to draw its fields.
func actionRow(parent *models.ExtensionRecord, act models.PluginAction, method string) models.ExtensionRecord {
	title := strings.TrimSpace(act.Title)
	if title == "" {
		title = method
	}
	return models.ExtensionRecord{
		Kind:        models.KindExtension,
		Type:        models.ExtPluginBaseType,
		Name:        title,
		Description: act.Description,
		PluginID:    parent.PluginID,
		Action:      method,
		ParentID:    parent.ID,
		Icon:        actionIcon(parent, act),
		Parameters:  formParameters(act.Form),
		Outbound:    act.Outbound,
	}
}

// actionIcon prefers the icon the action names, and falls back to the icon the
// user picked for the plugin so a palette of actions still reads as one family.
func actionIcon(parent *models.ExtensionRecord, act models.PluginAction) models.Icon {
	if name := strings.TrimSpace(act.Icon.Icon); name != "" {
		return models.Icon{Class: strings.TrimSpace(act.Icon.Ref), Name: name}
	}
	return parent.Icon
}

// formParameters converts the SDK's form descriptor — JSON documents carried as
// *strings* — into the record's parsed schema/ui objects and preserves its opaque
// renderer descriptor. A form that is absent
// or unparseable yields empty objects rather than an error: an action with no
// parameters is perfectly normal, and one plugin's malformed form must not fail
// the whole sync.
func formParameters(form models.FormBuilder) models.FormParameters {
	return models.FormParameters{
		Schema:   decodeFormDoc(form.Jsonschema),
		UI:       decodeFormDoc(form.Jsonui),
		Renderer: form.Renderer,
	}
}

func decodeFormDoc(doc string) map[string]any {
	out := map[string]any{}
	if s := strings.TrimSpace(doc); s != "" {
		_ = json.Unmarshal([]byte(s), &out)
	}
	return out
}
