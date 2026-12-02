//go:build integration

package integration

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
)

// TestMirrorsRequests checks that method, URI, headers and body reach the
// target unchanged, for every method and for empty, binary, large and
// chunked bodies. Host is the target's own, so that load balancers route
// the mirror to the target: the original host travels in X-Real-Host, as
// in production.
func TestMirrorsRequests(t *testing.T) {
	target := newRecorder(t, 0)
	targetHost := strings.TrimPrefix(target.URL, "http://")
	s := startStack(t, stackConfig{pipeline: []any{httpSink(target.URL, nil)}})

	allBytes := make([]byte, 256)
	for i := range allBytes {
		allBytes[i] = byte(i)
	}
	cases := []struct {
		name   string
		method string
		uri    string
		body   []byte
	}{
		{"GET with query", http.MethodGet, "/a/b%20c?x=1&y=%2F&z", nil},
		{"HEAD", http.MethodHead, "/head", nil},
		{"DELETE", http.MethodDelete, "/items/42", nil},
		{"OPTIONS", http.MethodOptions, "/", nil},
		{"POST form", http.MethodPost, "/form", []byte("a=1&b=two")},
		{"PUT binary", http.MethodPut, "/blob", bytes.Repeat(allBytes, 4)},
		{"PATCH JSON", http.MethodPatch, "/items/42", []byte(`{"op":"replace"}`)},
		{"POST 12 KiB", http.MethodPost, "/large", randomBody(1, 12*1024)},
	}

	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			header := http.Header{
				"Host":         {"www.example.com"},
				"X-Real-Host":  {"www.example.com"},
				"Content-Type": {"application/octet-stream"},
				"X-Case":       {strconv.Itoa(i)},
				"X-Multi":      {"one", "two"},
				"User-Agent":   {"integration-sender"},
			}
			require.True(t, s.send(c.method, c.uri, header, c.body))

			got := target.wait(t, i+1, 5*time.Second)[i]
			assert.Equal(t, c.method, got.Method)
			assert.Equal(t, c.uri, got.URI)
			assert.Equal(t, string(c.body), string(got.Body))
			assert.Equal(t, targetHost, got.Host)
			assert.Equal(t, int64(len(c.body)), got.ContentLength)
			assert.Empty(t, got.TransferEncoding)
			for _, name := range []string{"X-Real-Host", "Content-Type", "X-Case", "X-Multi", "User-Agent"} {
				assert.Equal(t, header[name], got.Header[name], name)
			}
		})
	}

	// HAProxy decodes a chunked body: the mirror sends it with a length.
	t.Run("POST chunked", func(t *testing.T) {
		body := []byte("sent in chunks")
		require.True(t, s.send(http.MethodPost, "/chunked", http.Header{"Transfer-Encoding": {"chunked"}}, body))

		got := target.wait(t, len(cases)+1, 5*time.Second)[len(cases)]
		assert.Equal(t, string(body), string(got.Body))
		assert.Equal(t, int64(len(body)), got.ContentLength)
		assert.Empty(t, got.TransferEncoding)
	})

	assert.Len(t, s.origin.requests(), len(cases)+1, "origin requests")
}

// TestBodiesStayIntactWhenSinkLags sends many concurrent requests with
// distinct bodies while the sink lags behind a decouple queue, so that
// queued requests outlive the SPOE frames they were decoded from. Every
// body must reach the target unchanged.
func TestBodiesStayIntactWhenSinkLags(t *testing.T) {
	const n = 300

	target := newRecorder(t, 2*time.Millisecond)
	s := startStack(t, stackConfig{pipeline: []any{
		module("control.decouple", obj{"queue_size": n}),
		httpSink(target.URL, obj{"parallel": 2}),
	}})

	bodies := make([][]byte, n)
	for i := range bodies {
		bodies[i] = randomBody(int64(i), 1+i*37%4096)
	}
	s.sendConcurrently(n, 16, func(i int) (string, string, http.Header, []byte) {
		return http.MethodPost, fmt.Sprintf("/upload/%d", i), http.Header{"X-Id": {strconv.Itoa(i)}}, bodies[i]
	})

	corrupted := 0
	for _, got := range target.wait(t, n, 30*time.Second) {
		i, err := strconv.Atoi(got.Header.Get("X-Id"))
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("/upload/%d", i), got.URI)
		if !bytes.Equal(bodies[i], got.Body) {
			corrupted++
		}
	}
	assert.Zero(t, corrupted, "requests whose body changed on the way")
}

// TestDropsTruncatedBodies sends a body larger than HAProxy's buffer: the
// SPOE message only carries its beginning, so the agent must drop the
// request instead of mirroring a cut body.
func TestDropsTruncatedBodies(t *testing.T) {
	target := newRecorder(t, 0)
	admin := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s := startStack(t, stackConfig{
		adminAddr: admin,
		pipeline:  []any{obj{"type": "sink.http", "name": "sink", "config": obj{"target_url": target.URL, "timeout": "2s"}}},
	})

	// Larger than tune.bufsize (16 KiB by default).
	big := randomBody(2, 64*1024)
	require.True(t, s.send(http.MethodPost, "/big", nil, big))
	require.True(t, s.send(http.MethodPost, "/small", nil, []byte("small")))

	got := target.wait(t, 1, 5*time.Second)
	assert.Equal(t, "/small", got[0].URI)
	assert.Equal(t, float64(1), metric(t, admin, `spoe_truncated_bodies_total{module="source"}`))
	assert.NotContains(t, uris(target.requests()), "/big")
	for _, r := range s.origin.requests() {
		if r.URI == "/big" {
			assert.Equal(t, len(big), len(r.Body), "the origin gets the whole body")
		}
	}
}

// TestRoutesOnMeta maps the target sent in X-Mirroring-Target to a meta
// value and uses it as the sink's target URL, with the production pipeline.
func TestRoutesOnMeta(t *testing.T) {
	a, b := newRecorder(t, 0), newRecorder(t, 0)
	s := startStack(t, stackConfig{
		source: obj{"mapping": obj{"spoe_target": "meta.target"}},
		pipeline: []any{
			module("control.decouple", obj{}),
			httpSink("{req.meta.target.string}", obj{"parallel": 20}),
		},
	})

	for i := 0; i < 3; i++ {
		require.True(t, s.send(http.MethodGet, fmt.Sprintf("/a/%d", i), http.Header{"X-Mirroring-Target": {a.URL}}, nil))
	}
	require.True(t, s.send(http.MethodGet, "/b", http.Header{"X-Mirroring-Target": {b.URL}}, nil))

	a.wait(t, 3, 5*time.Second)
	b.wait(t, 1, 5*time.Second)
	time.Sleep(200 * time.Millisecond)
	assert.ElementsMatch(t, []string{"/a/0", "/a/1", "/a/2"}, uris(a.requests()))
	assert.Equal(t, []string{"/b"}, uris(b.requests()))
}

// TestFanout sends every request to two HTTP targets and a JSON file.
func TestFanout(t *testing.T) {
	const n = 20

	a, b := newRecorder(t, 0), newRecorder(t, 0)
	file := filepath.Join(t.TempDir(), "requests.json")
	s := startStack(t, stackConfig{pipeline: []any{
		module("control.fanout", []any{
			httpSink(a.URL, nil),
			httpSink(b.URL, nil),
			module("sink.file", obj{"path": file, "format": "json", "buffer_size": 1}),
		}),
	}})

	for i := 0; i < n; i++ {
		require.True(t, s.send(http.MethodPost, fmt.Sprintf("/fanout/%d", i), nil, []byte(strconv.Itoa(i))))
	}

	want := make([]string, n)
	for i := range want {
		want[i] = fmt.Sprintf("POST /fanout/%d %d", i, i)
	}
	for _, target := range []*recorder{a, b} {
		var got []string
		for _, r := range target.wait(t, n, 5*time.Second) {
			got = append(got, fmt.Sprintf("%s %s %s", r.Method, r.URI, r.Body))
		}
		assert.ElementsMatch(t, want, got, target.URL)
	}

	var written []string
	require.Eventually(t, func() bool {
		written = nil
		for _, r := range readJSONRequests(t, file) {
			if r.Path != warmupPath {
				written = append(written, fmt.Sprintf("%s %s %s", r.Method, r.Path, r.Body))
			}
		}
		return len(written) >= n
	}, 5*time.Second, 50*time.Millisecond)
	assert.ElementsMatch(t, want, written, file)
}

// TestDecoupleDropsInsteadOfSlowingClients checks that a slow target does
// not slow down client traffic when the sink is decoupled: requests that do
// not fit in the queue are dropped.
func TestDecoupleDropsInsteadOfSlowingClients(t *testing.T) {
	const (
		n     = 20
		delay = 300 * time.Millisecond
	)

	target := newRecorder(t, delay)
	s := startStack(t, stackConfig{pipeline: []any{
		module("control.decouple", obj{"queue_size": 1}),
		httpSink(target.URL, obj{"parallel": 1, "timeout": "5s"}),
	}})

	start := time.Now()
	for i := 0; i < n; i++ {
		require.True(t, s.send(http.MethodGet, fmt.Sprintf("/fast/%d", i), nil, nil))
	}
	elapsed := time.Since(start)

	assert.Less(t, elapsed, n*delay/4, "clients waited for the slow target")
	target.wait(t, 1, 5*time.Second)
	time.Sleep(3 * delay)
	assert.Less(t, len(target.requests()), n, "nothing was dropped")
}

// TestRateLimit checks that control.rate_limit spaces the mirrored
// requests and that control.split_by applies it per key.
func TestRateLimit(t *testing.T) {
	const rps = 5

	t.Run("global", func(t *testing.T) {
		const n = 8
		target := newRecorder(t, 0)
		s := startStack(t, stackConfig{pipeline: []any{
			module("control.decouple", obj{"queue_size": 100}),
			module("control.rate_limit", obj{"rps": rps}),
			httpSink(target.URL, nil),
		}})

		for i := 0; i < n; i++ {
			require.True(t, s.send(http.MethodGet, fmt.Sprintf("/rl/%d", i), nil, nil))
		}
		got := target.wait(t, n, 10*time.Second)
		spread := got[n-1].At.Sub(got[0].At)
		assert.GreaterOrEqual(t, spread, (n-2)*time.Second/rps, "requests were not rate limited")
	})

	t.Run("split by header", func(t *testing.T) {
		const tenants, perTenant = 3, 6
		target := newRecorder(t, 0)
		s := startStack(t, stackConfig{pipeline: []any{
			module("control.split_by", obj{
				"expr": "{req.header('X-Tenant')}",
				"pipeline": module("control.seq", []any{
					module("control.decouple", obj{"queue_size": 100}),
					module("control.rate_limit", obj{"rps": rps}),
				}),
			}),
			httpSink(target.URL, nil),
		}})

		start := time.Now()
		s.sendConcurrently(tenants*perTenant, tenants, func(i int) (string, string, http.Header, []byte) {
			return http.MethodGet, fmt.Sprintf("/split/%d", i), http.Header{"X-Tenant": {strconv.Itoa(i % tenants)}}, nil
		})
		got := target.wait(t, tenants*perTenant, 10*time.Second)
		elapsed := got[len(got)-1].At.Sub(start)

		// One shared limiter would need (tenants*perTenant-1)/rps = 3.4s.
		assert.GreaterOrEqual(t, elapsed, (perTenant-2)*time.Second/rps, "requests were not rate limited")
		assert.Less(t, elapsed, (tenants*perTenant-3)*time.Second/rps, "tenants shared one limiter")
		perKey := map[string]int{}
		for _, r := range got {
			perKey[r.Header.Get("X-Tenant")]++
		}
		assert.Equal(t, map[string]int{"0": perTenant, "1": perTenant, "2": perTenant}, perKey)
	})
}

// TestUnixSocket runs the agent on a Unix socket.
func TestUnixSocket(t *testing.T) {
	target := newRecorder(t, 0)
	s := startStack(t, stackConfig{
		unixSocket: true,
		pipeline:   []any{httpSink(target.URL, nil)},
	})

	require.True(t, s.send(http.MethodPost, "/unix", nil, []byte("over a socket")))
	got := target.wait(t, 1, 5*time.Second)
	assert.Equal(t, "/unix", got[0].URI)
	assert.Equal(t, "over a socket", string(got[0].Body))
}

// TestIdleTimeout checks that requests are mirrored when the source sets
// idle_timeout.
func TestIdleTimeout(t *testing.T) {
	target := newRecorder(t, 0)
	s := startStack(t, stackConfig{
		source:   obj{"idle_timeout": "30s"},
		pipeline: []any{httpSink(target.URL, nil)},
	})

	require.True(t, s.send(http.MethodGet, "/idle", nil, nil))
	assert.Equal(t, "/idle", target.wait(t, 1, 5*time.Second)[0].URI)
}

// TestAdminEndpoints checks the agent's health and metrics endpoints.
func TestAdminEndpoints(t *testing.T) {
	const n = 5

	target := newRecorder(t, 0)
	admin := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s := startStack(t, stackConfig{
		adminAddr: admin,
		pipeline:  []any{obj{"type": "sink.http", "name": "sink", "config": obj{"target_url": target.URL, "timeout": "2s"}}},
	})

	for i := 0; i < n; i++ {
		require.True(t, s.send(http.MethodGet, "/metrics-test", nil, nil))
	}
	// The source can't map this method: it drops the request.
	require.True(t, s.send("PROPFIND", "/dav", nil, nil))
	target.wait(t, n, 5*time.Second)

	res, err := http.Get("http://" + admin + "/health")
	require.NoError(t, err)
	res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	// The warm-up requests are counted too.
	assert.GreaterOrEqual(t, metric(t, admin, `requests_total{module="source"}`), float64(n))
	assert.GreaterOrEqual(t, metric(t, admin, `http_response_total{module="sink",status_code="200"}`), float64(n))
	assert.Equal(t, float64(1), metric(t, admin, `spoe_invalid_messages_total{module="source"}`))
	assert.NotContains(t, uris(target.requests()), "/dav")
}

// TestClientTrafficSurvivesFailures checks that client traffic is served
// when the agent or the target is unavailable, that mirroring resumes
// after an agent restart, and that malformed SPOE frames only close their
// connection.
func TestClientTrafficSurvivesFailures(t *testing.T) {
	t.Run("agent down", func(t *testing.T) {
		s := startStack(t, stackConfig{agentDown: true})
		for i := 0; i < 5; i++ {
			require.True(t, s.send(http.MethodPost, "/no-agent", nil, []byte("body")))
		}
		assert.Len(t, s.origin.requests(), 5)
	})

	t.Run("target down", func(t *testing.T) {
		closed := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
		s := startStack(t, stackConfig{pipeline: []any{httpSink(closed, nil)}})
		for i := 0; i < 20; i++ {
			require.True(t, s.send(http.MethodGet, "/no-target", nil, nil))
		}
		assert.Len(t, s.origin.requests(), 20)
	})

	t.Run("agent restart", func(t *testing.T) {
		target := newRecorder(t, 0)
		s := startStack(t, stackConfig{pipeline: []any{httpSink(target.URL, nil)}})

		require.True(t, s.send(http.MethodGet, "/before", nil, nil))
		target.wait(t, 1, 5*time.Second)

		s.restartAgent()
		require.True(t, s.send(http.MethodGet, "/after", nil, nil))
		got := target.wait(t, 2, 5*time.Second)
		assert.Equal(t, "/before", got[0].URI)
		assert.Equal(t, "/after", got[len(got)-1].URI)
	})

	t.Run("malformed SPOE frames", func(t *testing.T) {
		target := newRecorder(t, 0)
		s := startStack(t, stackConfig{pipeline: []any{httpSink(target.URL, nil)}})

		for _, frame := range [][]byte{
			{0, 0, 0, 5, 1, 0, 0, 0, 1}, // HAPROXY-HELLO cut after the flags
			{0xff, 0xff, 0xff, 0xff, 3}, // a NOTIFY announcing 4 GiB
			[]byte("GET / HTTP/1.1\r\n\r\n"),
		} {
			c, err := net.Dial("tcp", s.listen)
			require.NoError(t, err)
			c.Write(frame)
			c.SetReadDeadline(time.Now().Add(time.Second))
			c.Read(make([]byte, 64))
			c.Close()
		}

		require.True(t, s.send(http.MethodGet, "/after", nil, nil))
		assert.Equal(t, "/after", target.wait(t, 1, 5*time.Second)[0].URI)
	})
}

func uris(reqs []request) []string {
	res := make([]string, len(reqs))
	for i, r := range reqs {
		res[i] = r.URI
	}
	return res
}

// randomBody returns size reproducible random bytes.
func randomBody(seed int64, size int) []byte {
	b := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func readJSONRequests(t *testing.T, path string) []*mirror.Request {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	defer f.Close()

	var reqs []*mirror.Request
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		r := &mirror.Request{}
		if protojson.Unmarshal(sc.Bytes(), r) == nil {
			reqs = append(reqs, r)
		}
	}
	return reqs
}

// metric returns the value of an exact series from the agent's /metrics.
func metric(t *testing.T, admin, series string) float64 {
	t.Helper()
	res, err := http.Get("http://" + admin + "/metrics")
	require.NoError(t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)

	for _, line := range bytes.Split(b, []byte("\n")) {
		if v, ok := bytes.CutPrefix(line, []byte(series+" ")); ok {
			f, err := strconv.ParseFloat(string(v), 64)
			require.NoError(t, err)
			return f
		}
	}
	t.Fatalf("series %s not found", series)
	return 0
}
