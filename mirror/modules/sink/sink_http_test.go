package sink

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTP(t *testing.T) {
	reqCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/index.html", r.URL.Path)
		assert.Equal(t, r.Header["X-My-Header"], []string{"value1", "value2"})
		assert.Equal(t, r.Header["X-Other-Header"], []string{"value3"})
		reqCount++
	}))

	mod, err := NewHTTP(&mirror.ModuleContext{}, []byte(`{"target_url": "`+server.URL+`", "timeout": "10s"}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request, 1)
	in <- &mirror.Request{
		Method: mirror.Method_GET,
		Path:   "/index.html",
		Headers: map[string]*mirror.HeaderValue{
			"X-My-Header":    {Values: []string{"value1", "value2"}},
			"X-Other-Header": {Values: []string{"value3"}},
		},
	}

	mod.SetInput(in)
	close(in)

	<-mod.Output()

	require.Equal(t, 1, reqCount)
}
func TestHTTP_dynamic_target(t *testing.T) {
	reqCount1 := 0
	server1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/index.html", r.URL.Path)
		assert.Equal(t, r.Header["X-My-Header"], []string{"value1_1", "value1_2"})
		assert.Equal(t, r.Header["X-Other-Header"], []string{"value1_3"})
		reqCount1++
	}))

	reqCount2 := 0
	server2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/index.html", r.URL.Path)
		assert.Equal(t, r.Header["X-My-Header"], []string{"value2_1", "value2_2"})
		assert.Equal(t, r.Header["X-Other-Header"], []string{"value2_3"})
		reqCount2++
	}))

	mod, err := NewHTTP(&mirror.ModuleContext{}, []byte(`{"target_url": "{req.meta.target.string}", "timeout": "10s"}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request, 2)
	in <- &mirror.Request{
		Method: mirror.Method_GET,
		Path:   "/index.html",
		Meta: map[string]*mirror.MetaValue{
			"target": {Value: &mirror.MetaValue_String_{String_: server1.URL}},
		},
		Headers: map[string]*mirror.HeaderValue{
			"X-My-Header":    {Values: []string{"value1_1", "value1_2"}},
			"X-Other-Header": {Values: []string{"value1_3"}},
		},
	}
	in <- &mirror.Request{
		Method: mirror.Method_GET,
		Path:   "/index.html",
		Meta: map[string]*mirror.MetaValue{
			"target": {Value: &mirror.MetaValue_String_{String_: server2.URL}},
		},
		Headers: map[string]*mirror.HeaderValue{
			"X-My-Header":    {Values: []string{"value2_1", "value2_2"}},
			"X-Other-Header": {Values: []string{"value2_3"}},
		},
	}

	mod.SetInput(in)
	close(in)

	<-mod.Output()
	require.Equal(t, 1, reqCount1)
	require.Equal(t, 1, reqCount2)

}

// TestHTTP_content_length checks that the body is sent with its length,
// and that the target gets its own host: load balancers route the mirror to
// the target by Host, so the mirrored Host must not be kept.
func TestHTTP_content_length(t *testing.T) {
	type received struct {
		host          string
		contentLength int64
		chunked       bool
		body          string
	}
	got := make(chan received, 1)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- received{
			host:          r.Host,
			contentLength: r.ContentLength,
			chunked:       len(r.TransferEncoding) > 0,
			body:          string(b),
		}
	}))
	defer server.Close()

	mod, err := NewHTTP(&mirror.ModuleContext{}, []byte(`{"target_url": "`+server.URL+`", "timeout": "10s"}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request, 1)
	in <- &mirror.Request{
		Method: mirror.Method_POST,
		Path:   "/submit?a=1",
		Headers: map[string]*mirror.HeaderValue{
			"Host":           {Values: []string{"www.example.com"}},
			"Content-Length": {Values: []string{"5"}},
		},
		Body: []byte("hello"),
	}

	mod.SetInput(in)
	close(in)
	for range mod.Output() {
	}

	r := <-got
	require.Equal(t, server.Listener.Addr().String(), r.host)
	require.Equal(t, int64(5), r.contentLength)
	require.False(t, r.chunked)
	require.Equal(t, "hello", r.body)
}

func TestHTTP_parallel(t *testing.T) {
	const parallel = 4
	const total = 50

	var current, maxSeen, count int32
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&current, 1)
		for {
			m := atomic.LoadInt32(&maxSeen)
			if n <= m || atomic.CompareAndSwapInt32(&maxSeen, m, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		atomic.AddInt32(&current, -1)
		atomic.AddInt32(&count, 1)
	}))
	defer server.Close()

	mod, err := NewHTTP(&mirror.ModuleContext{}, []byte(`{"target_url": "`+server.URL+`", "timeout": "10s", "parallel": 4}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request)
	mod.SetInput(in)
	for i := 0; i < total; i++ {
		in <- &mirror.Request{Method: mirror.Method_GET, Path: "/"}
	}
	close(in)
	for range mod.Output() {
	}

	require.Equal(t, int32(total), atomic.LoadInt32(&count))
	require.LessOrEqual(t, atomic.LoadInt32(&maxSeen), int32(parallel))
}
