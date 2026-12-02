package source

import (
	"bytes"
	"encoding/json"
	"io"
	"io/ioutil"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const preamble = "\x00\x00\x00\x7b\x01\x00\x00\x00\x01\x00\x00\x12\x73\x75\x70\x70" +
	"\x6f\x72\x74\x65\x64\x2d\x76\x65\x72\x73\x69\x6f\x6e\x73\x08\x03" +
	"\x32\x2e\x30\x0e\x6d\x61\x78\x2d\x66\x72\x61\x6d\x65\x2d\x73\x69" +
	"\x7a\x65\x03\xfc\xf0\x06\x0c\x63\x61\x70\x61\x62\x69\x6c\x69\x74" +
	"\x69\x65\x73\x08\x0a\x70\x69\x70\x65\x6c\x69\x6e\x69\x6e\x67\x09" +
	"\x65\x6e\x67\x69\x6e\x65\x2d\x69\x64\x08\x24\x38\x41\x38\x33\x35" +
	"\x32\x39\x45\x2d\x42\x33\x34\x30\x2d\x34\x42\x38\x37\x2d\x39\x34" +
	"\x41\x45\x2d\x42\x44\x38\x31\x36\x46\x42\x45\x39\x33\x32\x46"

func dialSPOE(t *testing.T, path string) net.Conn {
	conn, err := net.Dial("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

type spoeTestCase struct {
	name     string
	spoe     []byte
	expected *mirror.Request
}

var spoeTestCases = []spoeTestCase{
	{
		name: "GET request",
		spoe: []byte("\x00\x00\x00\x8d\x03\x00\x00\x00\x01\x07\x01\x06\x6d\x69\x72\x72" +
			"\x6f\x72\x05\x06\x6d\x65\x74\x68\x6f\x64\x08\x03\x47\x45\x54\x04" +
			"\x70\x61\x74\x68\x08\x09\x2f\x74\x68\x65\x2f\x70\x61\x74\x68\x03" +
			"\x76\x65\x72\x08\x03\x31\x2e\x31\x07\x68\x65\x61\x64\x65\x72\x73" +
			"\x09\x48\x04\x48\x6f\x73\x74\x0f\x31\x32\x37\x2e\x30\x2e\x30\x2e" +
			"\x31\x3a\x31\x30\x30\x38\x30\x0a\x55\x73\x65\x72\x2d\x41\x67\x65" +
			"\x6e\x74\x0b\x63\x75\x72\x6c\x2f\x37\x2e\x36\x34\x2e\x30\x06\x41" +
			"\x63\x63\x65\x70\x74\x03\x2a\x2f\x2a\x08\x58\x2d\x48\x65\x61\x64" +
			"\x65\x72\x05\x76\x61\x6c\x75\x65\x00\x00\x04\x62\x6f\x64\x79\x09\x00"),
		expected: &mirror.Request{
			Method:      mirror.Method_GET,
			Path:        "/the/path",
			HttpVersion: mirror.HTTPVersion_HTTP1_1,
			Headers: map[string]*mirror.HeaderValue{
				"Host":       {Values: []string{"127.0.0.1:10080"}},
				"User-Agent": {Values: []string{"curl/7.64.0"}},
				"Accept":     {Values: []string{"*/*"}},
				"X-Header":   {Values: []string{"value"}},
			},
			Body: []byte{},
		},
	},
	{
		name: "POST request",
		spoe: []byte("\x00\x00\x00\xba\x03\x00\x00\x00\x01\x05\x01\x06\x6d\x69\x72\x72" +
			"\x6f\x72\x05\x06\x6d\x65\x74\x68\x6f\x64\x08\x04\x50\x4f\x53\x54" +
			"\x04\x70\x61\x74\x68\x08\x01\x2f\x03\x76\x65\x72\x08\x03\x31\x2e" +
			"\x31\x07\x68\x65\x61\x64\x65\x72\x73\x09\x79\x04\x48\x6f\x73\x74" +
			"\x0f\x31\x32\x37\x2e\x30\x2e\x30\x2e\x31\x3a\x31\x30\x30\x38\x30" +
			"\x0a\x55\x73\x65\x72\x2d\x41\x67\x65\x6e\x74\x0b\x63\x75\x72\x6c" +
			"\x2f\x37\x2e\x36\x34\x2e\x30\x06\x41\x63\x63\x65\x70\x74\x03\x2a" +
			"\x2f\x2a\x0e\x43\x6f\x6e\x74\x65\x6e\x74\x2d\x4c\x65\x6e\x67\x74" +
			"\x68\x01\x33\x0c\x43\x6f\x6e\x74\x65\x6e\x74\x2d\x54\x79\x70\x65" +
			"\x21\x61\x70\x70\x6c\x69\x63\x61\x74\x69\x6f\x6e\x2f\x78\x2d\x77" +
			"\x77\x77\x2d\x66\x6f\x72\x6d\x2d\x75\x72\x6c\x65\x6e\x63\x6f\x64" +
			"\x65\x64\x00\x00\x04\x62\x6f\x64\x79\x09\x03\x48\x45\x59"),
		expected: &mirror.Request{
			Method:      mirror.Method_POST,
			Path:        "/",
			HttpVersion: mirror.HTTPVersion_HTTP1_1,
			Headers: map[string]*mirror.HeaderValue{
				"Host":           {Values: []string{"127.0.0.1:10080"}},
				"User-Agent":     {Values: []string{"curl/7.64.0"}},
				"Accept":         {Values: []string{"*/*"}},
				"Content-Length": {Values: []string{"3"}},
				"Content-Type":   {Values: []string{"application/x-www-form-urlencoded"}},
			},
			Body: []byte("HEY"),
		},
	},
}

var spoeCustomMappingTestCase = []spoeTestCase{
	{
		name: "Custom var and mapping with defaults",
		spoe: []byte("\x00\x00\x00\x8e\x03\x00\x00\x00\x01\x00\x01\x06\x6d\x69\x72\x72" +
			"\x6f\x72\x06\x06\x6d\x65\x74\x68\x6f\x64\x08\x03\x47\x45\x54\x09" +
			"\x68\x74\x74\x70\x5f\x70\x61\x74\x68\x08\x01\x2f\x03\x76\x65\x72" +
			"\x08\x03\x31\x2e\x31\x07\x68\x65\x61\x64\x65\x72\x73\x09\x39\x04" +
			"\x68\x6f\x73\x74\x0f\x31\x32\x37\x2e\x30\x2e\x30\x2e\x31\x3a\x31" +
			"\x30\x30\x38\x30\x0a\x75\x73\x65\x72\x2d\x61\x67\x65\x6e\x74\x0b" +
			"\x63\x75\x72\x6c\x2f\x37\x2e\x36\x34\x2e\x30\x06\x61\x63\x63\x65" +
			"\x70\x74\x03\x2a\x2f\x2a\x00\x00\x04\x62\x6f\x64\x79\x09\x00\x06" +
			"\x6d\x79\x5f\x76\x61\x72\x08\x0a\x74\x65\x73\x74\x5f\x76\x61\x6c" +
			"\x75\x65"),
		expected: &mirror.Request{
			Method:      mirror.Method_GET,
			Path:        "/",
			HttpVersion: mirror.HTTPVersion_HTTP1_1,
			Headers: map[string]*mirror.HeaderValue{
				"Host":       {Values: []string{"127.0.0.1:10080"}},
				"User-Agent": {Values: []string{"curl/7.64.0"}},
				"Accept":     {Values: []string{"*/*"}},
			},
			Body: []byte{},
			Meta: map[string]*mirror.MetaValue{
				"my_var": {
					Value: &mirror.MetaValue_String_{String_: "test_value"},
				},
			},
		},
	},
}

func TestHAProxySPOE(t *testing.T) {
	for _, testCase := range spoeTestCases {
		t.Run(testCase.name, func(t *testing.T) {
			name, err := ioutil.TempDir("/tmp", "http-mirror-test")
			require.NoError(t, err)
			defer os.RemoveAll(name)

			mod, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`{"listen_addr": "@`+name+`spoe.sock"}`))
			require.NoError(t, err)

			go func() {
				conn := dialSPOE(t, name+"spoe.sock")

				conn.Write([]byte(preamble))
				conn.Write(testCase.spoe)
			}()

			req := <-mod.Output()
			require.NotNil(t, req.Time)
			require.WithinDuration(t, time.Now(), req.Time.AsTime(), time.Minute)
			req.Time = nil
			require.True(t, proto.Equal(testCase.expected, req), "got %v", req)
		})
	}
}

func TestHAProxySPOECustomMapping(t *testing.T) {
	for _, testCase := range spoeCustomMappingTestCase {
		t.Run(testCase.name, func(t *testing.T) {
			name, err := ioutil.TempDir("/tmp", "http-mirror-test")
			require.NoError(t, err)
			defer os.RemoveAll(name)

			mod, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`
				{
					"listen_addr": "@`+name+`spoe.sock",
					"mapping": {
						"http_path": "path",
						"my_var": "meta.my_var"
					}
				}
			`))
			require.NoError(t, err)

			go func() {
				conn := dialSPOE(t, name+"spoe.sock")

				conn.Write([]byte(preamble))
				conn.Write(testCase.spoe)
			}()

			req := <-mod.Output()
			require.NotNil(t, req.Time)
			require.WithinDuration(t, time.Now(), req.Time.AsTime(), time.Minute)
			req.Time = nil
			require.True(t, proto.Equal(testCase.expected, req), "got %v", req)
		})
	}
}

func TestParseIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		in       string
		expected time.Duration
	}{
		{`{}`, 30 * time.Second},
		{`{"idle_timeout": "30s"}`, 30 * time.Second},
		{`{"idle_timeout": "1m"}`, time.Minute},
		{`{"idle_timeout": "45"}`, 45 * time.Second},
		{`{"idle_timeout": 45}`, 45 * time.Second},
	} {
		t.Run(tc.in, func(t *testing.T) {
			cfg := HAProxySPOEConfig{}
			require.NoError(t, json.Unmarshal([]byte(tc.in), &cfg))
			d, err := parseIdleTimeout(cfg.IdleTimeout)
			require.NoError(t, err)
			require.Equal(t, tc.expected, d)
		})
	}

	_, err := parseIdleTimeout("soon")
	require.Error(t, err)
}

// socketDir returns a directory short enough for unix socket paths, which
// t.TempDir() under a long TMPDIR is not.
func socketDir(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "spoe")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestHAProxySPOEMappingIsolation(t *testing.T) {
	dir := socketDir(t)

	custom, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`{
		"listen_addr": "@`+filepath.Join(dir, "custom.sock")+`",
		"mapping": {"http_path": "path", "my_var": "meta.my_var"}
	}`))
	require.NoError(t, err)
	require.Contains(t, custom.(*HAProxySPOE).mapping, "http_path")

	plain, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`{
		"listen_addr": "@`+filepath.Join(dir, "plain.sock")+`"
	}`))
	require.NoError(t, err)
	require.NotContains(t, plain.(*HAProxySPOE).mapping, "http_path")
	require.NotContains(t, plain.(*HAProxySPOE).mapping, "my_var")
	require.Len(t, defaultMappingConfig, 5)
}

func TestHAProxySPOEKeepsNonSocketFile(t *testing.T) {
	path := filepath.Join(socketDir(t), "not-a-socket")
	require.NoError(t, os.WriteFile(path, []byte("data"), 0o600))

	_, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`{"listen_addr": "@`+path+`"}`))
	require.Error(t, err)

	b, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "data", string(b))
}

func TestHAProxySPOEDropsUnknownMethod(t *testing.T) {
	dir := socketDir(t)
	sock := filepath.Join(dir, "spoe.sock")

	ctx := &mirror.ModuleContext{Name: "spoe-drop-test"}
	mod, err := NewHAProxySPOE(ctx, []byte(`{"listen_addr": "@`+sock+`"}`))
	require.NoError(t, err)

	bad := bytes.Replace(spoeTestCases[0].spoe, []byte("\x03GET"), []byte("\x03XYZ"), 1)
	require.NotEqual(t, spoeTestCases[0].spoe, bad)

	conn := dialSPOE(t, sock)
	conn.Write([]byte(preamble))
	conn.Write(bad)
	conn.Write(spoeTestCases[1].spoe)

	// The library handles frames concurrently: only the POST comes out, and
	// the other one is counted as invalid.
	req := <-mod.Output()
	require.Equal(t, mirror.Method_POST, req.Method)
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(spoeInvalidTotal.WithLabelValues("spoe-drop-test")) == 1
	}, 500*time.Millisecond, time.Millisecond)
	select {
	case req := <-mod.Output():
		t.Fatalf("request with an unknown method was forwarded: %v", &req)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestMapMetaTypes(t *testing.T) {
	for _, tc := range []struct {
		in       interface{}
		expected *mirror.MetaValue
	}{
		{"s", &mirror.MetaValue{Value: &mirror.MetaValue_String_{String_: "s"}}},
		{[]byte("b"), &mirror.MetaValue{Value: &mirror.MetaValue_String_{String_: "b"}}},
		{net.ParseIP("10.0.0.1").To4(), &mirror.MetaValue{Value: &mirror.MetaValue_String_{String_: "10.0.0.1"}}},
		{net.ParseIP("2001:db8::1"), &mirror.MetaValue{Value: &mirror.MetaValue_String_{String_: "2001:db8::1"}}},
		{int32(-3), &mirror.MetaValue{Value: &mirror.MetaValue_Int{Int: -3}}},
		{uint32(443), &mirror.MetaValue{Value: &mirror.MetaValue_Int{Int: 443}}},
		{int64(-1 << 40), &mirror.MetaValue{Value: &mirror.MetaValue_Int{Int: -1 << 40}}},
		{uint64(1 << 40), &mirror.MetaValue{Value: &mirror.MetaValue_Int{Int: 1 << 40}}},
		{true, &mirror.MetaValue{Value: &mirror.MetaValue_Bool{Bool: true}}},
		{nil, nil},
	} {
		req := mirror.Request{}
		require.NoError(t, mapMeta("k")(&req, tc.in))
		if tc.expected == nil {
			require.NotContains(t, req.Meta, "k")
			continue
		}
		require.True(t, proto.Equal(tc.expected, req.Meta["k"]), "%T: got %v", tc.in, req.Meta["k"])
	}
}

// haproxy-spoe-go v1.0.8 wrote its DISCONNECT frame, when a connection
// closed, while its reply goroutine could still be writing an ACK: go test
// -race reported it as soon as a test closed a connection.
func TestHAProxySPOECloseWhileReplying(t *testing.T) {
	sock := filepath.Join(socketDir(t), "spoe.sock")
	mod, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`{"listen_addr": "@`+sock+`"}`))
	require.NoError(t, err)

	const conns = 20
	for i := 0; i < conns; i++ {
		go func() {
			conn, err := net.Dial("unix", sock)
			if err != nil {
				return
			}
			conn.Write([]byte(preamble))
			// Wait for AGENT-HELLO, then close right after NOTIFY, while the
			// agent handles it and writes the ACK.
			conn.Read(make([]byte, 1024))
			conn.Write(spoeTestCases[0].spoe)
			conn.Close()
		}()
	}

	// Every NOTIFY is handled before its connection is closed.
	n := 0
	timeout := time.After(500 * time.Millisecond)
loop:
	for {
		select {
		case <-mod.Output():
			n++
		case <-timeout:
			break loop
		}
	}
	require.Equal(t, conns, n)
}

func TestHAProxySPOEIdleTimeout(t *testing.T) {
	sock := filepath.Join(socketDir(t), "spoe.sock")
	_, err := NewHAProxySPOE(&mirror.ModuleContext{}, []byte(`{"listen_addr": "@`+sock+`", "idle_timeout": "100ms"}`))
	require.NoError(t, err)

	conn := dialSPOE(t, sock)
	conn.Write([]byte(preamble))

	// The agent answers HELLO, then closes the connection once it has been
	// idle for 100ms.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	start := time.Now()
	_, err = io.ReadAll(conn)
	require.NoError(t, err)
	require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	require.Less(t, time.Since(start), time.Second)
}

func TestDecodeHeaders(t *testing.T) {
	h, err := decodeHeaders([]byte("\x04Host\x07a.b.com\x01X\x011\x01X\x012\x00\x00"))
	require.NoError(t, err)
	require.Equal(t, http.Header{"Host": {"a.b.com"}, "X": {"1", "2"}}, h)

	long := strings.Repeat("v", 300)
	h, err = decodeHeaders(append([]byte("\x01L\xfc\x03"), long+"\x00\x00"...))
	require.NoError(t, err)
	require.Equal(t, long, h.Get("L"))

	for _, bad := range []string{"\x04Hos", "\x04Host\x07a.b", "\x00\x00\x01X", "\x04Host\xf0"} {
		_, err := decodeHeaders([]byte(bad))
		require.Error(t, err, "%q", bad)
	}
}

func TestHAProxySPOEMalformedFrame(t *testing.T) {
	sock := filepath.Join(socketDir(t), "spoe.sock")
	ctx := &mirror.ModuleContext{Name: "spoe-malformed-test"}
	mod, err := NewHAProxySPOE(ctx, []byte(`{"listen_addr": "@`+sock+`"}`))
	require.NoError(t, err)

	conn := dialSPOE(t, sock)
	conn.Write([]byte(preamble))
	conn.Read(make([]byte, 1024))
	// A NOTIFY frame whose message name claims 48 bytes and has 3: the
	// library panics decoding it.
	conn.Write([]byte("\x00\x00\x00\x0b\x03\x00\x00\x00\x01\x07\x01\x30abc"))

	// The connection is closed, the process survives and serves the next one.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = io.ReadAll(conn)
	require.NoError(t, err)
	// The library closes the connection while the panic unwinds, before
	// serve recovers it and counts it.
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(spoeInvalidTotal.WithLabelValues("spoe-malformed-test")) == 1
	}, time.Second, time.Millisecond)

	conn = dialSPOE(t, sock)
	conn.Write([]byte(preamble))
	conn.Write(spoeTestCases[0].spoe)
	req := <-mod.Output()
	require.Equal(t, "/the/path", req.Path)
}

func TestHAProxySPOEFrameTooLong(t *testing.T) {
	sock := filepath.Join(socketDir(t), "spoe.sock")
	ctx := &mirror.ModuleContext{Name: "spoe-too-long-test"}
	mod, err := NewHAProxySPOE(ctx, []byte(`{"listen_addr": "@`+sock+`"}`))
	require.NoError(t, err)

	for _, header := range []string{"\xff\xff\xff\xff\x03", "\x00\x00\x00\x00\x03"} {
		conn := dialSPOE(t, sock)
		conn.Write([]byte(header))
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err = io.ReadAll(conn)
		require.NoError(t, err, "%q: the connection is closed", header)
	}
	require.Equal(t, 2.0, testutil.ToFloat64(spoeInvalidTotal.WithLabelValues("spoe-too-long-test")))

	// Frames split across reads are followed.
	conn := dialSPOE(t, sock)
	for _, b := range append([]byte(preamble), spoeTestCases[0].spoe...) {
		conn.Write([]byte{b})
	}
	req := <-mod.Output()
	require.Equal(t, "/the/path", req.Path)
}

func TestSPOEConnCheckFrames(t *testing.T) {
	c := &spoeConn{}
	stream := append([]byte(preamble), spoeTestCases[0].spoe...)
	stream = append(stream, spoeTestCases[1].spoe...)
	for _, size := range []int{1, 3, 7, len(stream)} {
		for i := 0; i < len(stream); i += size {
			require.NoError(t, c.checkFrames(stream[i:min(i+size, len(stream))]))
		}
		require.Zero(t, c.left)
		require.Zero(t, c.headerLen)
	}
	require.Error(t, c.checkFrames([]byte{0, 0x20, 0, 1}))
}

func TestTruncatedBody(t *testing.T) {
	cl := func(v ...string) map[string]*mirror.HeaderValue {
		return map[string]*mirror.HeaderValue{"Content-Length": {Values: v}}
	}
	cases := []struct {
		name      string
		req       *mirror.Request
		truncated bool
	}{
		{"complete", &mirror.Request{Headers: cl("5"), Body: []byte("12345")}, false},
		{"truncated", &mirror.Request{Headers: cl("10"), Body: []byte("12345")}, true},
		{"empty body announced", &mirror.Request{Headers: cl("3"), Body: []byte{}}, true},
		{"no Content-Length (chunked)", &mirror.Request{Headers: map[string]*mirror.HeaderValue{}, Body: []byte("123")}, false},
		{"invalid Content-Length", &mirror.Request{Headers: cl("abc"), Body: []byte("123")}, false},
		{"body not mapped", &mirror.Request{Headers: cl("10")}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, truncated := truncatedBody(c.req)
			require.Equal(t, c.truncated, truncated)
		})
	}
}
