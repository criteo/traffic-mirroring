//go:build integration

// Package integration runs traffic-mirroring against a real HAProxy.
//
// Each test starts its own stack: the sender sends requests through
// HAProxy to the origin, HAProxy mirrors them over SPOE to the agent (the
// traffic-mirroring binary) and the agent replays them to the targets. The
// sender, origin and targets run in the test process; HAProxy is the
// `haproxy` binary, or the HAPROXY_IMAGE Docker image when it is set.
package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// warmupPath is sent until the SPOE exchange works; recorders ignore it.
	warmupPath   = "/__warmup"
	startTimeout = 20 * time.Second
)

var agentBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "traffic-mirroring-integration")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	agentBin = filepath.Join(dir, "traffic-mirroring")
	build := exec.Command("go", "build", "-o", agentBin, "../..")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building the agent:", err)
		os.Exit(1)
	}

	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// obj and module keep agent configurations readable in the tests.
type obj = map[string]any

func module(typ string, cfg any) obj {
	return obj{"type": typ, "config": cfg}
}

func httpSink(url string, extra obj) obj {
	cfg := obj{"target_url": url, "timeout": "2s"}
	for k, v := range extra {
		cfg[k] = v
	}
	return module("sink.http", cfg)
}

type stackConfig struct {
	// pipeline is the list of modules after source.haproxy_spoe.
	pipeline []any
	// source is merged into the source.haproxy_spoe configuration.
	source obj
	// adminAddr is the agent's top-level listen_addr (metrics, UI).
	adminAddr string
	// unixSocket makes the agent listen on a Unix socket.
	unixSocket bool
	// agentDown starts HAProxy without the agent.
	agentDown bool
}

type stack struct {
	t        *testing.T
	cfg      stackConfig
	dir      string
	frontend string
	listen   string
	origin   *recorder
	agent    *process
	client   *http.Client
}

func startStack(t *testing.T, cfg stackConfig) *stack {
	t.Helper()

	s := &stack{
		t:      t,
		cfg:    cfg,
		dir:    t.TempDir(),
		origin: newRecorder(t, 0),
		client: &http.Client{Timeout: 10 * time.Second},
	}
	t.Cleanup(s.client.CloseIdleConnections)

	frontendPort := freePort(t)
	s.frontend = fmt.Sprintf("http://127.0.0.1:%d", frontendPort)

	listen := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	agentAddr := listen
	if cfg.unixSocket {
		sock := filepath.Join(s.dir, "agent.sock")
		listen, agentAddr = "@"+sock, "unix@"+sock
	}

	s.listen = listen
	source := obj{"listen_addr": listen}
	for k, v := range cfg.source {
		source[k] = v
	}
	pipeline := append([]any{obj{
		"type":   "source.haproxy_spoe",
		"name":   "source",
		"config": source,
	}}, cfg.pipeline...)
	agentCfg := obj{"pipeline": pipeline}
	if cfg.adminAddr != "" {
		agentCfg["listen_addr"] = cfg.adminAddr
	}
	b, err := json.MarshalIndent(agentCfg, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, "agent.json"), b, 0o644))

	vars := obj{
		"Dir":          s.dir,
		"FrontendPort": frontendPort,
		"OriginAddr":   strings.TrimPrefix(s.origin.URL, "http://"),
		"AgentAddr":    agentAddr,
	}
	render(t, "haproxy.cfg", s.dir, vars)
	render(t, "spoe.cfg", s.dir, vars)

	if !cfg.agentDown {
		s.startAgent()
	}
	startHAProxy(t, s.dir)
	waitDial(t, "tcp", fmt.Sprintf("127.0.0.1:%d", frontendPort))

	if !cfg.agentDown {
		s.warmup()
	}
	return s
}

func (s *stack) startAgent() {
	s.t.Helper()

	s.agent = startProcess(s.t, s.dir, "agent", agentBin,
		"-c", filepath.Join(s.dir, "agent.json"), "-log-level", "debug")
	if sock, ok := strings.CutPrefix(s.listen, "@"); ok {
		waitDial(s.t, "unix", sock)
	} else {
		waitDial(s.t, "tcp", s.listen)
	}
}

// restartAgent stops the agent and starts it again on the same address.
func (s *stack) restartAgent() {
	s.t.Helper()
	s.agent.stop()
	s.startAgent()
	s.warmup()
}

// warmup sends requests until one goes through the SPOE agent without
// error, so that tests do not depend on HAProxy's connection setup.
func (s *stack) warmup() {
	s.t.Helper()

	deadline := time.Now().Add(startTimeout)
	for {
		res, err := s.client.Get(s.frontend + warmupPath)
		if err == nil {
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.StatusCode == http.StatusOK && res.Header.Get("X-Mirror-Err") == "" {
				return
			}
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("SPOE exchange never succeeded: %v %v", err, res)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// send sends a request through HAProxy and checks that the origin answered
// it and that HAProxy reported no SPOE error. It is safe to call from
// several goroutines.
func (s *stack) send(method, uri string, header http.Header, body []byte) bool {
	req, err := http.NewRequest(method, s.frontend+uri, bytes.NewReader(body))
	if !assert.NoError(s.t, err) {
		return false
	}
	for k, v := range header {
		req.Header[k] = v
	}
	// The client ignores Header["Host"] and Header["Transfer-Encoding"].
	if host := header.Get("Host"); host != "" {
		req.Host = host
	}
	if header.Get("Transfer-Encoding") == "chunked" {
		req.ContentLength = -1
	}

	res, err := s.client.Do(req)
	if !assert.NoError(s.t, err) {
		return false
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()

	ok := assert.Equal(s.t, http.StatusOK, res.StatusCode, "%s %s", method, uri)
	spoeErr := res.Header.Get("X-Mirror-Err")
	if s.cfg.agentDown {
		ok = assert.NotEmpty(s.t, spoeErr, "SPOE error without an agent") && ok
	} else {
		ok = assert.Empty(s.t, spoeErr, "SPOE error for %s %s", method, uri) && ok
	}
	return ok
}

// sendConcurrently sends n requests built by makeReq over workers
// connections.
func (s *stack) sendConcurrently(n, workers int, makeReq func(i int) (string, string, http.Header, []byte)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				s.send(makeReq(i))
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

// request is what an origin or a target received.
type request struct {
	Method           string
	URI              string
	Host             string
	Header           http.Header
	ContentLength    int64
	TransferEncoding []string
	Body             []byte
	At               time.Time
}

// recorder is an HTTP server that records the requests it receives.
type recorder struct {
	URL   string
	delay time.Duration

	mu   sync.Mutex
	reqs []request
}

func newRecorder(t *testing.T, delay time.Duration) *recorder {
	r := &recorder{delay: delay}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	r.URL = srv.URL
	return r
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if req.URL.Path == warmupPath {
		return
	}

	time.Sleep(r.delay)

	r.mu.Lock()
	r.reqs = append(r.reqs, request{
		Method:           req.Method,
		URI:              req.RequestURI,
		Host:             req.Host,
		Header:           req.Header,
		ContentLength:    req.ContentLength,
		TransferEncoding: req.TransferEncoding,
		Body:             body,
		At:               time.Now(),
	})
	r.mu.Unlock()
}

func (r *recorder) requests() []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]request(nil), r.reqs...)
}

// wait returns the recorded requests once there are at least n.
func (r *recorder) wait(t *testing.T, n int, timeout time.Duration) []request {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		reqs := r.requests()
		if len(reqs) >= n {
			return reqs
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s received %d requests, want %d", r.URL, len(reqs), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// process is a child process whose output goes to <dir>/<name>.log.
type process struct {
	t       *testing.T
	name    string
	cmd     *exec.Cmd
	exited  chan struct{}
	stopped bool
}

func startProcess(t *testing.T, dir, name string, argv ...string) *process {
	t.Helper()

	logPath := filepath.Join(dir, name+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	require.NoError(t, err)

	p := &process{t: t, name: name, exited: make(chan struct{})}
	p.cmd = exec.Command(argv[0], argv[1:]...)
	p.cmd.Stdout, p.cmd.Stderr = logFile, logFile
	require.NoError(t, p.cmd.Start(), "starting %s", name)

	go func() {
		p.cmd.Wait()
		logFile.Close()
		close(p.exited)
	}()

	t.Cleanup(func() {
		select {
		case <-p.exited:
			if !p.stopped {
				t.Errorf("%s exited during the test: %s", name, p.cmd.ProcessState)
			}
		default:
			p.stop()
		}
		if t.Failed() {
			if b, err := os.ReadFile(logPath); err == nil {
				t.Logf("%s log:\n%s", name, tail(b, 100))
			}
		}
	})
	return p
}

func (p *process) stop() {
	p.stopped = true
	p.cmd.Process.Kill()
	<-p.exited
}

func startHAProxy(t *testing.T, dir string) {
	t.Helper()

	cfg := filepath.Join(dir, "haproxy.cfg")
	image := os.Getenv("HAPROXY_IMAGE")
	if image == "" {
		startProcess(t, dir, "haproxy", "haproxy", "-db", "-f", cfg)
		return
	}

	name := fmt.Sprintf("traffic-mirroring-it-%d", time.Now().UnixNano())
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	startProcess(t, dir, "haproxy", "docker", "run", "--rm", "--name", name,
		"--network", "host", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", dir+":"+dir, image, "haproxy", "-db", "-f", cfg)
}

func render(t *testing.T, name, dir string, vars obj) {
	t.Helper()
	tmpl, err := template.ParseFiles(filepath.Join("testdata", name+".tmpl"))
	require.NoError(t, err)
	f, err := os.Create(filepath.Join(dir, name))
	require.NoError(t, err)
	defer f.Close()
	require.NoError(t, tmpl.Execute(f, vars))
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func waitDial(t *testing.T, network, addr string) {
	t.Helper()
	deadline := time.Now().Add(startTimeout)
	for {
		c, err := net.Dial(network, addr)
		if err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s never accepted connections: %s", network, addr, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func tail(b []byte, lines int) []byte {
	all := bytes.Split(bytes.TrimRight(b, "\n"), []byte("\n"))
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return bytes.Join(all, []byte("\n"))
}
