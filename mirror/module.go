package mirror

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	RequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "requests_total",
		Help: "The total number of requests handled by the module",
	}, []string{"module"})
)

type ModuleContext struct {
	Type string
	Name string
	// Names gives default names to the modules this one creates.
	Names *Namer

	rpsLock sync.Mutex
	rpsSec  int64
	rpsCur  int
	rpsPrev int
}

func (c *ModuleContext) Role() string {
	return strings.Split(c.Type, ".")[0]
}

func (c *ModuleContext) HandledRequest() {
	c.countRequest(time.Now())
	RequestsTotal.WithLabelValues(c.Name).Inc()
}

// countRequest counts requests per wall-clock second. It replaces a goroutine
// per module that reset a counter every second and never stopped, which
// control.split_by leaked each time it created a pipeline.
func (c *ModuleContext) countRequest(now time.Time) {
	c.rpsLock.Lock()
	defer c.rpsLock.Unlock()

	sec := now.Unix()
	if sec != c.rpsSec {
		if sec == c.rpsSec+1 {
			c.rpsPrev = c.rpsCur
		} else {
			c.rpsPrev = 0
		}
		c.rpsCur = 0
		c.rpsSec = sec
	}
	c.rpsCur++
}

// RPS returns the number of requests handled during the last full second.
func (c *ModuleContext) RPS() int {
	return c.rpsAt(time.Now())
}

func (c *ModuleContext) rpsAt(now time.Time) int {
	c.rpsLock.Lock()
	defer c.rpsLock.Unlock()

	switch now.Unix() {
	case c.rpsSec:
		return c.rpsPrev
	case c.rpsSec + 1:
		return c.rpsCur
	default:
		return 0
	}
}

// Namer gives modules without a name in the config a default one,
// "<type>.<n>", numbered per type in creation order.
type Namer struct {
	lock sync.Mutex
	next map[string]int
}

func NewNamer() *Namer {
	return &Namer{next: map[string]int{}}
}

func (n *Namer) Name(moduleType string) string {
	n.lock.Lock()
	defer n.lock.Unlock()

	name := fmt.Sprintf("%s.%d", moduleType, n.next[moduleType])
	n.next[moduleType]++
	return name
}

// Clone returns a Namer that gives the same names as n from now on, without
// advancing n.
func (n *Namer) Clone() *Namer {
	if n == nil {
		return NewNamer()
	}

	n.lock.Lock()
	defer n.lock.Unlock()

	c := NewNamer()
	for k, v := range n.next {
		c.next[k] = v
	}
	return c
}

// Module is a step of a pipeline. Requests are passed by pointer and may be
// shared: control.fanout sends the same request to all its children. Modules
// must not modify the requests they receive.
type Module interface {
	Context() *ModuleContext
	SetInput(<-chan *Request)
	Output() <-chan *Request
	Children() [][]Module
}
