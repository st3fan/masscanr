package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// scanPlanExclusionIDs decodes the only writable ScanPlan relationship. A nil
// result means omitted; an empty slice explicitly clears all references.
func scanPlanExclusionIDs(raw json.RawMessage) (*[]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var relationships map[string]json.RawMessage
	if err := json.Unmarshal(raw, &relationships); err != nil || relationships == nil || len(relationships) != 1 {
		return nil, fmt.Errorf("invalid scan plan relationships")
	}
	value, ok := relationships["exclusions"]
	if !ok {
		return nil, fmt.Errorf("only exclusions relationship is writable")
	}
	var relationship struct {
		Data *[]struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"data"`
	}
	d := json.NewDecoder(bytes.NewReader(value))
	d.DisallowUnknownFields()
	if err := d.Decode(&relationship); err != nil || relationship.Data == nil {
		return nil, fmt.Errorf("invalid exclusions relationship")
	}
	ids := make([]string, 0, len(*relationship.Data))
	seen := map[string]bool{}
	for _, ref := range *relationship.Data {
		if ref.Type != "exclusions" || ref.ID == "" || seen[ref.ID] {
			return nil, fmt.Errorf("invalid or duplicate exclusion reference")
		}
		seen[ref.ID] = true
		ids = append(ids, ref.ID)
	}
	return &ids, nil
}

func resourceLimit(c fiber.Ctx) (int, error) {
	limit := 100
	if text := c.Query("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 1000 {
			return 0, fmt.Errorf("limit must be 1..1000")
		}
		limit = n
	}
	return limit, nil
}

func (a *API) createTarget(c fiber.Ctx) error {
	var in struct {
		Name    string   `json:"name"`
		Entries []string `json:"entries"`
	}
	if err := decode(c, &in); err != nil {
		return bad(c, err)
	}
	if !validName(in.Name) {
		return bad(c, fmt.Errorf("target name must contain 1..200 bytes"))
	}
	if _, err := NormalizeTargetEntries(in.Entries); err != nil {
		return bad(c, err)
	}
	target, err := a.Store.CreateTarget(c.Context(), in.Name, in.Entries)
	if err != nil {
		return problem(c, err)
	}
	c.Set("Location", "/v1/targets/"+target.ID)
	return respond(c, 201, target)
}

func (a *API) getTarget(c fiber.Ctx) error {
	target, err := a.Store.GetTarget(c.Context(), c.Params("id"))
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, target)
}

func (a *API) getTargetByName(c fiber.Ctx) error {
	name, err := targetNameParam(c)
	if err != nil {
		return bad(c, err)
	}
	target, err := a.Store.GetTargetByName(c.Context(), name)
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, target)
}

func (a *API) listTargets(c fiber.Ctx) error {
	limit, err := resourceLimit(c)
	if err != nil {
		return bad(c, err)
	}
	targets, err := a.Store.ListTargets(c.Context(), c.Query("after"), limit)
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, targets)
}

func (a *API) patchTarget(c fiber.Ctx) error {
	return a.patchTargetID(c, c.Params("id"))
}

func (a *API) patchTargetByName(c fiber.Ctx) error {
	name, err := targetNameParam(c)
	if err != nil {
		return bad(c, err)
	}
	target, err := a.Store.GetTargetByName(c.Context(), name)
	if err != nil {
		return problem(c, err)
	}
	return a.patchTargetID(c, target.ID)
}

func targetNameParam(c fiber.Ctx) (string, error) {
	name, err := url.PathUnescape(c.Params("name"))
	if err != nil || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("invalid target name path")
	}
	return name, nil
}

func (a *API) patchTargetID(c fiber.Ctx, id string) error {
	var in struct {
		Revision int64     `json:"revision"`
		Entries  *[]string `json:"entries"`
		Archived *bool     `json:"archived"`
	}
	if err := decodeForID(c, &in, id); err != nil {
		return bad(c, err)
	}
	if in.Revision < 1 || in.Entries == nil && in.Archived == nil {
		return bad(c, fmt.Errorf("revision and changed attributes are required"))
	}
	if in.Entries != nil {
		if _, err := NormalizeTargetEntries(*in.Entries); err != nil {
			return bad(c, err)
		}
	}
	if in.Archived != nil && !*in.Archived {
		return bad(c, fmt.Errorf("archived may only be set to true"))
	}
	target, err := a.Store.UpdateTarget(c.Context(), id, in.Revision, TargetPatch{Entries: in.Entries, Archived: in.Archived})
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, target)
}

func scanPlanPortSetIDs(single *string, multiple []string, inline bool) ([]string, error) {
	if single != nil {
		if multiple != nil {
			return nil, fmt.Errorf("provide only one of port_set_ids or port_set_id")
		}
		multiple = []string{*single}
	}
	if multiple == nil {
		return nil, nil
	}
	if len(multiple) == 0 || inline {
		return nil, fmt.Errorf("provide a nonempty Port Set selection or inline settings.ports")
	}
	seen := make(map[string]bool, len(multiple))
	for _, id := range multiple {
		if id == "" || seen[id] {
			return nil, fmt.Errorf("Port Set IDs must be nonempty and unique")
		}
		seen[id] = true
	}
	return multiple, nil
}

type invalidPlanSettings struct{ error }

func planWriteProblem(c fiber.Ctx, err error) error {
	var invalid invalidPlanSettings
	if errors.As(err, &invalid) {
		return bad(c, invalid)
	}
	return problem(c, err)
}

func (a *API) createScanPlan(c fiber.Ctx) error {
	var in struct {
		Name       string            `json:"name"`
		TargetID   string            `json:"target_id"`
		TargetName string            `json:"target_name"`
		PortSetID  *string           `json:"port_set_id"`
		PortSetIDs []string          `json:"port_set_ids"`
		Settings   *ScanPlanSettings `json:"settings"`
	}
	relationships, err := decodeForIDRelationships(c, &in, "", true)
	if err != nil {
		return bad(c, err)
	}
	exclusionIDs, err := scanPlanExclusionIDs(relationships)
	if err != nil {
		return bad(c, err)
	}
	if !validName(in.Name) || (in.TargetID == "") == (in.TargetName == "") {
		return bad(c, fmt.Errorf("scan plan name and exactly one of target_id or target_name are required"))
	}
	var target Target
	// The relationship defaults to an empty set when omitted.
	if in.TargetName != "" {
		target, err = a.Store.GetTargetByName(c.Context(), in.TargetName)
	} else {
		target, err = a.Store.GetTarget(c.Context(), in.TargetID)
	}
	if err != nil {
		return problem(c, err)
	}
	if target.ArchivedAt != nil {
		return problem(c, ErrConflict)
	}
	settings := DefaultScanPlanSettings()
	if in.Settings != nil {
		settings = *in.Settings
	}
	portSetIDs, err := scanPlanPortSetIDs(in.PortSetID, in.PortSetIDs, in.Settings != nil && in.Settings.Ports != "")
	if err != nil {
		return bad(c, err)
	}
	var refs []string
	if exclusionIDs != nil {
		refs = *exclusionIDs
	}
	plan, err := a.Store.createScanPlan(c.Context(), in.Name, target.ID, portSetIDs, settings, refs)
	if err != nil {
		return planWriteProblem(c, err)
	}
	c.Set("Location", "/v1/scan-plans/"+plan.ID)
	return respond(c, 201, plan)
}

func (a *API) getScanPlan(c fiber.Ctx) error {
	plan, err := a.Store.GetScanPlan(c.Context(), c.Params("id"))
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, plan)
}

func (a *API) listScanPlans(c fiber.Ctx) error {
	limit, err := resourceLimit(c)
	if err != nil {
		return bad(c, err)
	}
	plans, err := a.Store.ListScanPlans(c.Context(), c.Query("after"), limit)
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, plans)
}

func (a *API) patchScanPlan(c fiber.Ctx) error {
	var in struct {
		Revision   int64                      `json:"revision"`
		Name       *string                    `json:"name"`
		TargetID   *string                    `json:"target_id"`
		TargetName *string                    `json:"target_name"`
		PortSetID  *string                    `json:"port_set_id"`
		PortSetIDs []string                   `json:"port_set_ids"`
		Settings   map[string]json.RawMessage `json:"settings"`
		Archived   *bool                      `json:"archived"`
	}
	relationships, err := decodeForIDRelationships(c, &in, c.Params("id"), true)
	if err != nil {
		return bad(c, err)
	}
	exclusionIDs, err := scanPlanExclusionIDs(relationships)
	if err != nil {
		return bad(c, err)
	}
	if in.Revision < 1 || in.Name == nil && in.TargetID == nil && in.TargetName == nil && in.PortSetID == nil && in.PortSetIDs == nil && len(in.Settings) == 0 && in.Archived == nil && exclusionIDs == nil {
		return bad(c, fmt.Errorf("revision and changed attributes are required"))
	}
	if in.Archived != nil {
		if !*in.Archived || in.Name != nil || in.TargetID != nil || in.TargetName != nil || in.PortSetID != nil || in.PortSetIDs != nil || len(in.Settings) != 0 || exclusionIDs != nil {
			return bad(c, fmt.Errorf("archived may only be set to true on its own"))
		}
		plan, err := a.Store.ArchiveScanPlan(c.Context(), c.Params("id"), in.Revision)
		if err != nil {
			return problem(c, err)
		}
		return respond(c, 200, plan)
	}
	if in.TargetID != nil && in.TargetName != nil {
		return bad(c, fmt.Errorf("provide only one of target_id or target_name"))
	}
	_, inlinePorts := in.Settings["ports"]
	portSetIDs, err := scanPlanPortSetIDs(in.PortSetID, in.PortSetIDs, inlinePorts)
	if err != nil {
		return bad(c, err)
	}
	plan, err := a.Store.GetScanPlan(c.Context(), c.Params("id"))
	if err != nil {
		return problem(c, err)
	}
	if plan.Revision != in.Revision {
		return problem(c, ErrConflict)
	}
	if in.PortSetID != nil && len(plan.PortSetIDs) > 1 {
		return problem(c, fmt.Errorf("%w: use port_set_ids to change a multi-set selection", ErrConflict))
	}
	if plan.ArchivedAt != nil {
		return problem(c, ErrConflict)
	}
	if exclusionIDs != nil {
		plan.ExclusionIDs = *exclusionIDs
	}
	if in.Name != nil {
		plan.Name = *in.Name
	}
	if in.TargetID != nil {
		plan.TargetID = *in.TargetID
	}
	if in.TargetName != nil {
		target, e := a.Store.GetTargetByName(c.Context(), *in.TargetName)
		if e != nil {
			return problem(c, e)
		}
		plan.TargetID = target.ID
	}
	if len(in.Settings) > 0 {
		data, _ := json.Marshal(plan.Settings)
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(data, &fields); err != nil {
			return problem(c, err)
		}
		for key, value := range in.Settings {
			if _, ok := fields[key]; !ok && key != "banner_discovery" {
				return bad(c, fmt.Errorf("unknown scan plan setting %q", key))
			}
			fields[key] = value
		}
		data, err = json.Marshal(fields)
		if err != nil {
			return problem(c, err)
		}
		if err = json.Unmarshal(data, &plan.Settings); err != nil {
			return bad(c, fmt.Errorf("invalid scan plan settings"))
		}
	}
	if !validName(plan.Name) || plan.TargetID == "" {
		return bad(c, fmt.Errorf("scan plan name and target_id are required"))
	}
	plan, err = a.Store.updateScanPlan(c.Context(), plan, in.Revision, portSetIDs, inlinePorts)
	if err != nil {
		return planWriteProblem(c, err)
	}
	return respond(c, 200, plan)
}

func (a *API) listPlanRuns(c fiber.Ctx) error {
	limit, err := resourceLimit(c)
	if err != nil {
		return bad(c, err)
	}
	runs, err := a.Store.ListRunsForPlan(c.Context(), c.Params("id"), c.Query("after"), limit)
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, runs)
}
