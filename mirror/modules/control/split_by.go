package control

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/config"
	"github.com/criteo/traffic-mirroring/mirror/expr"
	"github.com/criteo/traffic-mirroring/mirror/registry"
	log "github.com/sirupsen/logrus"
)

const (
	SplitByName = "control.split_by"
)

func init() {
	registry.Register(SplitByName, NewSplitBy)
}

type SplitByConfig struct {
	Expr     *expr.AnyExpr   `json:"expr,omitempty"`
	Pipeline json.RawMessage `json:"pipeline,omitempty"`
}

type splitByModule struct {
	e             interface{}
	in            chan *mirror.Request
	mod           mirror.Module
	lastMessageAt time.Time
}

type SplitBy struct {
	cfg SplitByConfig
	// names gives every pipeline the names of the one built to check the
	// config, so metric labels don't grow with each new value.
	names       *mirror.Namer
	ctx         *mirror.ModuleContext
	out         chan *mirror.Request
	modules     map[interface{}]*splitByModule
	modulesLock sync.Mutex
	// spare is the pipeline built to check the config, used for the first
	// value.
	spare mirror.Module
	// forwarders counts the goroutines copying pipeline outputs to out.
	forwarders sync.WaitGroup

	reapEvery     time.Duration
	inactiveAfter time.Duration
}

func NewSplitBy(ctx *mirror.ModuleContext, cfg []byte) (mirror.Module, error) {
	c := SplitByConfig{}
	err := json.Unmarshal(cfg, &c)
	if err != nil {
		return nil, err
	}

	// check that the module compiles
	names := ctx.Names.Clone()
	spare, err := config.CreateModule(c.Pipeline, ctx.Names)
	if err != nil {
		return nil, err
	}

	mod := &SplitBy{
		cfg:           c,
		names:         names,
		out:           make(chan *mirror.Request),
		ctx:           ctx,
		modules:       map[interface{}]*splitByModule{},
		spare:         spare,
		reapEvery:     time.Minute,
		inactiveAfter: time.Minute,
	}
	return mod, nil
}

func (m *SplitBy) Context() *mirror.ModuleContext {
	return m.ctx
}

func (m *SplitBy) Children() [][]mirror.Module {
	m.modulesLock.Lock()
	defer m.modulesLock.Unlock()

	res := [][]mirror.Module{}
	for _, m := range m.modules {
		res = append(res, []mirror.Module{
			NewVirtual(&mirror.ModuleContext{
				Type: "virtual.split_by",
				Name: fmt.Sprint(m.e),
			}),
			m.mod,
		})
	}

	sort.Slice(res, func(i, j int) bool {
		a := res[i][0].Context().Name
		b := res[j][0].Context().Name

		return a < b
	})

	if len(res) == 0 {
		res = append(res, []mirror.Module{
			NewVirtual(&mirror.ModuleContext{
				Type: "virtual.split_by",
				Name: "Awaiting data",
			}),
		})
	}

	return res
}

func (m *SplitBy) Output() <-chan *mirror.Request {
	return m.out
}

// SetInput routes each request to the pipeline of its value. One goroutine
// sends to the pipelines and closes their inputs, so it can send without
// holding modulesLock: a slow pipeline no longer blocks the web UI, and the
// reaper can't close an input during a send.
func (m *SplitBy) SetInput(c <-chan *mirror.Request) {
	go func() {
		reap := time.NewTicker(m.reapEvery)
		defer reap.Stop()

		for {
			select {
			case r, ok := <-c:
				if !ok {
					m.shutdown()
					return
				}

				m.ctx.HandledRequest()

				in, err := m.selectIn(r)
				if err != nil {
					log.Errorf("%s: %s", SplitByName, err)
					continue
				}

				in <- r
			case <-reap.C:
				m.reapInactive()
			}
		}
	}()
}

func (m *SplitBy) selectIn(r *mirror.Request) (chan *mirror.Request, error) {
	e, err := m.cfg.Expr.Eval(r)
	if err != nil {
		return nil, err
	}

	m.modulesLock.Lock()
	defer m.modulesLock.Unlock()

	if mod, ok := m.modules[e]; ok {
		mod.lastMessageAt = time.Now()
		return mod.in, nil
	}

	log.Debugf("%s: creating pipeline for value %q", SplitByName, e)
	mod := m.spare
	m.spare = nil
	if mod == nil {
		mod, err = config.CreateModule(m.cfg.Pipeline, m.names.Clone())
		if err != nil {
			return nil, err
		}
	}

	m.forwarders.Add(1)
	go func() {
		defer m.forwarders.Done()
		for r := range mod.Output() {
			m.out <- r
		}
	}()

	smod := &splitByModule{
		e:             e,
		in:            make(chan *mirror.Request),
		mod:           mod,
		lastMessageAt: time.Now(),
	}
	mod.SetInput(smod.in)
	m.modules[e] = smod

	return smod.in, nil
}

func (m *SplitBy) reapInactive() {
	m.modulesLock.Lock()
	defer m.modulesLock.Unlock()

	for k, mod := range m.modules {
		if time.Since(mod.lastMessageAt) > m.inactiveAfter {
			log.Debugf("%s: destroying inactive pipeline for value %q", SplitByName, k)
			close(mod.in)
			delete(m.modules, k)
		}
	}
}

// shutdown closes every pipeline and closes out once they have all flushed
// their output. Closing out right away made the pipelines still forwarding
// panic on a send to a closed channel.
func (m *SplitBy) shutdown() {
	m.modulesLock.Lock()
	for k, mod := range m.modules {
		close(mod.in)
		delete(m.modules, k)
	}
	m.modulesLock.Unlock()

	m.forwarders.Wait()
	close(m.out)
}
