package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/registry"
)

type pipeline struct {
	inner mirror.Module
}

func (p *pipeline) Context() *mirror.ModuleContext {
	return p.inner.Context()
}

func (p *pipeline) Children() [][]mirror.Module {
	return p.inner.Children()
}

func (p *pipeline) SetInput(c <-chan *mirror.Request) {
	p.inner.SetInput(c)
}
func (p *pipeline) Output() <-chan *mirror.Request {
	return p.inner.Output()
}
func (p *pipeline) UnmarshalJSON(b []byte) error {
	ctx := &mirror.ModuleContext{
		Name:  "Pipeline",
		Type:  "virtual.pipeline",
		Names: mirror.NewNamer(),
	}
	m, err := registry.Create("control.seq", ctx, b)
	if err != nil {
		return err
	}

	p.inner = m
	return nil
}

type Config struct {
	ListenAddr string `json:"listen_addr,omitempty"`

	Pipeline *pipeline `json:"pipeline,omitempty"`
}

// Create reads a config: an object with "pipeline" and an optional
// "listen_addr", or a bare pipeline (a list of modules), the form the README
// used to show.
func Create(r io.Reader) (Config, error) {
	cfg := Config{}

	b, err := io.ReadAll(r)
	if err != nil {
		return cfg, fmt.Errorf("error reading config: %w", err)
	}

	if trimmed := bytes.TrimSpace(b); len(trimmed) > 0 && trimmed[0] == '[' {
		cfg.Pipeline = &pipeline{}
		err = json.Unmarshal(trimmed, cfg.Pipeline)
	} else {
		err = json.Unmarshal(b, &cfg)
	}
	if err != nil {
		return cfg, fmt.Errorf("error reading config: %w", err)
	}

	if cfg.Pipeline == nil {
		return cfg, errors.New("error reading config: pipeline is required")
	}

	return cfg, nil
}
