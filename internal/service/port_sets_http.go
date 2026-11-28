package service

import (
	"fmt"

	"github.com/gofiber/fiber/v3"
)

const portSetsPath = "/v1/port-sets"

func (a *API) createPortSet(c fiber.Ctx) error {
	var in struct {
		Name  string `json:"name"`
		Ports string `json:"ports"`
	}
	if err := decode(c, &in); err != nil {
		return bad(c, err)
	}
	if !validName(in.Name) {
		return bad(c, fmt.Errorf("port set name must contain 1..200 bytes"))
	}
	if _, err := normalizePortSpec(in.Ports); err != nil {
		return bad(c, err)
	}
	set, err := a.Store.CreatePortSet(c.Context(), in.Name, in.Ports)
	if err != nil {
		return problem(c, err)
	}
	c.Set("Location", portSetsPath+"/"+set.ID)
	return respond(c, 201, set)
}

func (a *API) listPortSets(c fiber.Ctx) error {
	limit, err := resourceLimit(c)
	if err != nil {
		return bad(c, err)
	}
	sets, err := a.Store.ListPortSets(c.Context(), c.Query("after"), limit)
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, sets)
}

func (a *API) getPortSet(c fiber.Ctx) error {
	set, err := a.Store.GetPortSet(c.Context(), c.Params("id"))
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, set)
}

func (a *API) patchPortSet(c fiber.Ctx) error {
	var patch PortSetPatch
	if err := decode(c, &patch); err != nil {
		return bad(c, err)
	}
	if err := patch.validate(); err != nil {
		return bad(c, err)
	}
	set, err := a.Store.UpdatePortSet(c.Context(), c.Params("id"), patch)
	if err != nil {
		return problem(c, err)
	}
	return respond(c, 200, set)
}
