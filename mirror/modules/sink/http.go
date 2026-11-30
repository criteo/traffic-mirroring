package sink

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/ioutil"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/expr"
	"github.com/criteo/traffic-mirroring/mirror/registry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	log "github.com/sirupsen/logrus"
)

const (
	HTTPName = "sink.http"
)

var (
	httpResponseTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "http_response_total",
		Help: "The total number of responses by status code",
	}, []string{"module", "status_code"})

	httpResponseTime = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_response_time_seconds",
		Help:    "Http response time",
		Buckets: prometheus.ExponentialBuckets(0.001, 4, 5),
	}, []string{"module"})
)

func init() {
	registry.Register(HTTPName, NewHTTP)
}

type HTTPConfig struct {
	FollowRedirects bool             `json:"follow_redirects,omitempty"`
	TargetURL       *expr.StringExpr `json:"target_url,omitempty"`
	Timeout         string           `json:"timeout,omitempty"`
	Parallel        int              `json:"parallel"`
}

type HTTP struct {
	ctx    *mirror.ModuleContext
	out    chan *mirror.Request
	client *http.Client
	cfg    HTTPConfig

	numWorkers int
}

func NewHTTP(ctx *mirror.ModuleContext, cfg []byte) (mirror.Module, error) {
	c := HTTPConfig{}

	err := json.Unmarshal(cfg, &c)
	if err != nil {
		return nil, err
	}

	timeout, err := time.ParseDuration(c.Timeout)
	if err != nil {
		return nil, fmt.Errorf("timeout: %w", err)
	}

	numWorkers := 10
	if c.Parallel > 0 {
		numWorkers = c.Parallel
	}

	httpClient := &http.Client{
		Timeout: timeout,
	}

	if !c.FollowRedirects {
		httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}

	mod := &HTTP{
		ctx:        ctx,
		cfg:        c,
		out:        make(chan *mirror.Request),
		client:     httpClient,
		numWorkers: numWorkers,
	}
	return mod, nil
}

func (m *HTTP) Context() *mirror.ModuleContext {
	return m.ctx
}

func (m *HTTP) Children() [][]mirror.Module {
	return nil
}

func (m *HTTP) Output() <-chan *mirror.Request {
	return m.out
}

// SetInput starts a fixed pool of numWorkers workers reading from c. The
// previous pool grew and shrank with a counter shared by the workers without
// synchronization, which could leave the counter at its maximum with no
// worker left and block the pipeline forever.
func (m *HTTP) SetInput(c <-chan *mirror.Request) {
	wg := sync.WaitGroup{}
	wg.Add(m.numWorkers)
	for i := 0; i < m.numWorkers; i++ {
		go func() {
			defer wg.Done()
			for r := range c {
				m.sendRequest(r)
			}
		}()
	}

	go func() {
		wg.Wait()
		close(m.out)
	}()
}

func (m *HTTP) sendRequest(req *mirror.Request) {
	m.ctx.HandledRequest()
	baseURL, err := m.cfg.TargetURL.Eval(req)
	if err != nil {
		log.Errorf("%s: could not evaluate target URL: %s", HTTPName, err)
		return
	}
	url := baseURL + req.Path

	headers := http.Header{}
	for name, vals := range req.Headers {
		headers[name] = vals.Values
	}

	// bytes.NewReader lets http.NewRequest set ContentLength, so the body is
	// not sent chunked.
	hreq, err := http.NewRequest(
		req.Method.String(),
		url,
		bytes.NewReader(req.Body),
	)
	if err != nil {
		log.Errorf("%s: could not create request: %s", HTTPName, err)
		return
	}
	hreq.Header = headers

	start := time.Now()
	res, err := m.client.Do(hreq)
	if err != nil {
		log.Errorf("%s: %q: %s", HTTPName, url, err)
		return
	}

	httpResponseTime.WithLabelValues(m.ctx.Name).Observe(time.Since(start).Seconds())
	httpResponseTotal.WithLabelValues(m.ctx.Name, strconv.Itoa(res.StatusCode)).Inc()

	io.Copy(ioutil.Discard, res.Body)
	res.Body.Close()
}
