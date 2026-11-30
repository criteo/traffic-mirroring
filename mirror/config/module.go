package config

import (
	"encoding/json"
	"fmt"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/registry"
)

type Module struct {
	Type   string
	Name   string
	Config json.RawMessage
}

// CreateModule creates the module b describes. names gives it a default
// name when the config has none, and is passed on to the modules it creates;
// nil means a new Namer.
func CreateModule(b []byte, names *mirror.Namer) (mirror.Module, error) {
	mc := Module{}
	err := json.Unmarshal(b, &mc)
	if err != nil {
		return nil, fmt.Errorf("error reading module config: %w", err)
	}

	if names == nil {
		names = mirror.NewNamer()
	}

	name := mc.Name
	if name == "" {
		name = names.Name(mc.Type)
	}

	ctx := &mirror.ModuleContext{
		Type:  mc.Type,
		Name:  name,
		Names: names,
	}

	return registry.Create(mc.Type, ctx, mc.Config)
}

func CreateModules(b []byte, names *mirror.Namer) ([]mirror.Module, error) {
	res := []mirror.Module{}

	c := []json.RawMessage{}
	err := json.Unmarshal(b, &c)
	if err != nil {
		return nil, fmt.Errorf("error reading module config: %w", err)
	}

	if names == nil {
		names = mirror.NewNamer()
	}

	for _, mc := range c {
		mod, err := CreateModule(mc, names)
		if err != nil {
			return nil, err
		}

		res = append(res, mod)
	}

	return res, nil
}
