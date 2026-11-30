package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/expr"
	"github.com/criteo/traffic-mirroring/mirror/registry"
	log "github.com/sirupsen/logrus"
)

const (
	RateLimitName = "control.rate_limit"
)

func init() {
	registry.Register(RateLimitName, NewRateLimit)
}

type RateLimitConfig struct {
	RPS *expr.NumberExpr `json:"rps"`
}

type RateLimit struct {
	ctx *mirror.ModuleContext
	cfg RateLimitConfig
	out chan *mirror.Request

	// interval is set when rps doesn't depend on the request.
	interval time.Duration
}

func NewRateLimit(ctx *mirror.ModuleContext, cfg []byte) (mirror.Module, error) {
	c := RateLimitConfig{}
	err := json.Unmarshal(cfg, &c)
	if err != nil {
		return nil, err
	}

	if c.RPS == nil {
		return nil, errors.New("rps is required")
	}

	mod := &RateLimit{
		ctx: ctx,
		cfg: c,
		out: make(chan *mirror.Request),
	}

	if c.RPS.Static() {
		mod.interval, err = mod.evalInterval(&mirror.Request{})
		if err != nil {
			return nil, err
		}
	}

	return mod, nil
}

func (m *RateLimit) Context() *mirror.ModuleContext {
	return m.ctx
}

func (m *RateLimit) Children() [][]mirror.Module {
	return nil
}

func (m *RateLimit) Output() <-chan *mirror.Request {
	return m.out
}

func (m *RateLimit) SetInput(c <-chan *mirror.Request) {
	go func() {
		for r := range c {
			interval := m.interval
			if interval == 0 {
				// rps depends on the request: evaluate it for each one, so a
				// change (in a meta set by HAProxy, for example) applies
				// instead of the value of the first request.
				var err error
				interval, err = m.evalInterval(r)
				if err != nil {
					log.Errorf("%s: dropping request: %s", m.ctx.Name, err)
					continue
				}
			}

			start := time.Now()

			m.ctx.HandledRequest()
			m.out <- r

			time.Sleep(interval - time.Since(start))
		}
		close(m.out)
	}()
}

func (m *RateLimit) evalInterval(r *mirror.Request) (time.Duration, error) {
	v, err := m.cfg.RPS.EvalFloat(r)
	if err != nil {
		return 0, fmt.Errorf("cannot evaluate rps: %s", err)
	}

	// 1/0 made an interval of +Inf, which converts to a negative duration:
	// rps 0 meant no limit at all.
	if v <= 0 {
		return 0, fmt.Errorf("rps must be positive, got %v", v)
	}

	return time.Duration(float64(time.Second) / v), nil
}
