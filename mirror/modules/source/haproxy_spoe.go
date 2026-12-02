package source

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/registry"
	"github.com/negasus/haproxy-spoe-go/request"
	"github.com/negasus/haproxy-spoe-go/varint"
	"github.com/negasus/haproxy-spoe-go/worker"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	log "github.com/sirupsen/logrus"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	HAProxySPOEName        = "source.haproxy_spoe"
	DefaultSpoeIdleTimeout = 30

	// spoeMaxFrameSize is the longest frame accepted. HAProxy's frames are
	// at most tune.bufsize-4 bytes (16 KiB by default).
	spoeMaxFrameSize = 1 << 20
)

var (
	spoeInvalidTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "spoe_invalid_messages_total",
		Help: "The total number of SPOE messages and frames dropped because they could not be decoded or mapped",
	}, []string{"module"})

	spoeTruncatedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "spoe_truncated_bodies_total",
		Help: "The total number of requests dropped because HAProxy sent a body shorter than their Content-Length",
	}, []string{"module"})
)

func init() {
	registry.Register(HAProxySPOEName, NewHAProxySPOE)
}

type mappingFunc func(req *mirror.Request, value interface{}) error

var defaultMappingConfig = map[string]string{
	"method":  "method",
	"ver":     "ver",
	"path":    "path",
	"headers": "headers",
	"body":    "body",
}

type HAProxySPOEConfig struct {
	ListenAddr string `json:"listen_addr"`
	// A duration ("30s", "1m") or a number of seconds (30 or "30").
	IdleTimeout interface{} `json:"idle_timeout"`
	Mapping     map[string]string
}

type HAProxySPOE struct {
	cfg         HAProxySPOEConfig
	ctx         *mirror.ModuleContext
	out         chan *mirror.Request
	mapping     map[string]mappingFunc
	idleTimeout time.Duration
}

func NewHAProxySPOE(ctx *mirror.ModuleContext, cfg []byte) (mirror.Module, error) {
	mod := &HAProxySPOE{
		ctx:     ctx,
		out:     make(chan *mirror.Request),
		mapping: map[string]mappingFunc{},
	}

	err := json.Unmarshal(cfg, &mod.cfg)
	if err != nil {
		return nil, err
	}

	if len(mod.cfg.ListenAddr) == 0 {
		return nil, errors.New("listen_addr is required")
	}

	mod.idleTimeout, err = parseIdleTimeout(mod.cfg.IdleTimeout)
	if err != nil {
		return nil, err
	}

	// Copy the defaults: merging into defaultMappingConfig itself leaked the
	// mapping of one source into every source created after it.
	mappingCfg := map[string]string{}
	for k, v := range defaultMappingConfig {
		mappingCfg[k] = v
	}
	for k, v := range mod.cfg.Mapping {
		mappingCfg[k] = v
	}

	for k, v := range mappingCfg {
		switch v {
		case "method":
			mod.mapping[k] = mapMethod
		case "ver":
			mod.mapping[k] = mapVer
		case "path":
			mod.mapping[k] = mapPath
		case "headers":
			mod.mapping[k] = mapHeaders
		case "body":
			mod.mapping[k] = mapBody
		default:
			if !strings.HasPrefix(v, "meta.") {
				return nil, fmt.Errorf("unknown mapping key %q", v)
			}

			mod.mapping[k] = mapMeta(strings.TrimPrefix(v, "meta."))
		}
	}

	err = mod.start()
	if err != nil {
		return nil, err
	}

	return mod, nil
}

func parseIdleTimeout(v interface{}) (time.Duration, error) {
	switch t := v.(type) {
	case nil:
		return DefaultSpoeIdleTimeout * time.Second, nil
	case float64:
		return time.Duration(t * float64(time.Second)), nil
	case string:
		if secs, err := strconv.ParseFloat(t, 64); err == nil {
			return time.Duration(secs * float64(time.Second)), nil
		}
		d, err := time.ParseDuration(t)
		if err != nil {
			return 0, fmt.Errorf("idle_timeout: %w", err)
		}
		return d, nil
	default:
		return 0, fmt.Errorf("idle_timeout: unexpected type %T", v)
	}
}

func (m *HAProxySPOE) Context() *mirror.ModuleContext {
	return m.ctx
}

func (m *HAProxySPOE) Children() [][]mirror.Module {
	return nil
}

func (m *HAProxySPOE) Output() <-chan *mirror.Request {
	return m.out
}

func (m *HAProxySPOE) SetInput(c <-chan *mirror.Request) {
	log.Fatalf("%s: cannot accept input", HAProxySPOEName)
}

func (m *HAProxySPOE) start() error {
	var l net.Listener
	var err error
	if m.cfg.ListenAddr[0] == '@' {
		path := m.cfg.ListenAddr[1:]
		// Remove the socket a previous run left behind, and nothing else.
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
			os.Remove(path)
		}
		l, err = net.Listen("unix", path)
	} else {
		l, err = net.Listen("tcp", m.cfg.ListenAddr)
	}
	if err != nil {
		return err
	}

	log.Infof("%s: listening on %s", HAProxySPOEName, m.cfg.ListenAddr)

	go func() {
		err := m.serve(l)
		if err != nil {
			log.Errorf("%s: %s", HAProxySPOEName, err)
		}
		close(m.out)
	}()

	return nil
}

// serve does what agent.Serve does, and also contains a panic to its
// connection: the frame decoders of haproxy-spoe-go v1.0.9 don't check
// lengths, so a malformed frame panics, and without the recover a client
// sending one would bring the whole process down.
func (m *HAProxySPOE) serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return err
		}

		go func() {
			defer func() {
				if r := recover(); r != nil {
					spoeInvalidTotal.WithLabelValues(m.ctx.Name).Inc()
					log.Errorf("%s: closing connection after a malformed frame: %v", HAProxySPOEName, r)
					conn.Close()
				}
			}()

			worker.Handle(&spoeConn{
				Conn:    conn,
				timeout: m.idleTimeout,
				invalid: spoeInvalidTotal.WithLabelValues(m.ctx.Name),
			}, m.handleRequest, spoeLogger{})
		}()
	}
}

// handleRequest is called for each NOTIFY frame, in a goroutine of its own;
// the library ACKs the frame when it returns. The frame's buffer goes back to
// a pool then: mapBody copies the body, the other values are copies already.
func (m *HAProxySPOE) handleRequest(r *request.Request) {
	for _, msg := range *r.Messages {
		req := &mirror.Request{Time: timestamppb.Now()}

		// Drop a request with an argument that can't be mapped rather than
		// mirror it wrong: an unknown method used to be sent as GET.
		var mapErr error
		for _, arg := range msg.KV.Data() {
			f, ok := m.mapping[arg.Name]
			if !ok {
				continue
			}

			if err := f(req, arg.Value); err != nil && mapErr == nil {
				mapErr = fmt.Errorf("argument %q: %w", arg.Name, err)
			}
		}
		if mapErr != nil {
			spoeInvalidTotal.WithLabelValues(m.ctx.Name).Inc()
			log.Errorf("%s: dropping message: %s", HAProxySPOEName, mapErr)
			continue
		}

		// HAProxy only sends the part of the body that fits in a SPOE
		// frame: drop the request rather than mirror a cut body.
		if got, want, ok := truncatedBody(req); ok {
			spoeTruncatedTotal.WithLabelValues(m.ctx.Name).Inc()
			log.Debugf("%s: dropping %s %s: body truncated to %d of %d bytes", HAProxySPOEName, req.Method, req.Path, got, want)
			continue
		}

		m.ctx.HandledRequest()
		m.out <- req
	}
}

type spoeLogger struct{}

func (spoeLogger) Errorf(format string, args ...interface{}) {
	log.Errorf(HAProxySPOEName+": "+format, args...)
}

// spoeConn adds to a SPOE connection what negasus/haproxy-spoe-go v1.0.9
// lacks: timeouts, and a limit on the frame length.
type spoeConn struct {
	net.Conn
	timeout time.Duration
	invalid prometheus.Counter

	// header holds the length prefix of the next frame while it is read,
	// and left the bytes of the current frame still to come.
	header    [4]byte
	headerLen int
	left      uint32
}

// Read closes a connection idle for timeout, reporting it as closed by the
// peer (io.EOF), which the library handles as a normal end of connection.
// It also refuses a frame longer than spoeMaxFrameSize: the library
// allocates a buffer of the length announced by the 4-byte prefix before
// reading the frame, so 5 bytes announcing 4 GiB were enough to make the
// allocation fail, a fatal error no recover can catch.
func (c *spoeConn) Read(b []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(b)
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return n, io.EOF
	}
	if ferr := c.checkFrames(b[:n]); ferr != nil {
		c.invalid.Inc()
		return 0, ferr
	}
	return n, err
}

func (c *spoeConn) checkFrames(b []byte) error {
	for len(b) > 0 {
		if c.left > 0 {
			skip := uint32(len(b))
			if skip > c.left {
				skip = c.left
			}
			c.left -= skip
			b = b[skip:]
			continue
		}

		k := copy(c.header[c.headerLen:], b)
		c.headerLen += k
		b = b[k:]
		if c.headerLen < len(c.header) {
			return nil
		}

		c.headerLen = 0
		c.left = binary.BigEndian.Uint32(c.header[:])
		if c.left == 0 || c.left > spoeMaxFrameSize {
			return fmt.Errorf("invalid frame length %d", c.left)
		}
	}
	return nil
}

// Write gives up on a peer that doesn't read its ACKs, instead of blocking
// the handler forever.
func (c *spoeConn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func mapMethod(req *mirror.Request, value interface{}) error {
	method, ok := value.(string)
	if !ok {
		return fmt.Errorf("bad type %T received for method, expected string", value)
	}

	i, ok := mirror.Method_value[method]
	if !ok {
		return fmt.Errorf("unknown method %q", value)
	}

	req.Method = mirror.Method(i)
	return nil
}

func mapPath(req *mirror.Request, value interface{}) error {
	path, ok := value.(string)
	if !ok {
		return fmt.Errorf("bad type %T received for path, expected string", value)
	}

	req.Path = path
	return nil
}

func mapVer(req *mirror.Request, value interface{}) error {
	ver, ok := value.(string)
	if !ok {
		return fmt.Errorf("bad type %T received for http version, expected string", value)
	}

	switch ver {
	case "1.1":
		req.HttpVersion = mirror.HTTPVersion_HTTP1_1
	case "2", "2.0":
		req.HttpVersion = mirror.HTTPVersion_HTTP2
	default:
		req.HttpVersion = mirror.HTTPVersion_HTTP1_0
	}

	return nil
}

func mapHeaders(req *mirror.Request, value interface{}) error {
	rawHeaders, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("bad type %T received for headers, expected bytes", value)
	}

	headers, err := decodeHeaders(rawHeaders)
	if err != nil {
		return err
	}

	req.Headers = map[string]*mirror.HeaderValue{}
	for name, values := range headers {
		req.Headers[name] = &mirror.HeaderValue{Values: values}
	}

	return nil
}

func mapBody(req *mirror.Request, value interface{}) error {
	body, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("bad type %T received for body, expected bytes", value)
	}

	// body points into the SPOE frame buffer, which goes back to the pool
	// once the frame is ACKed and is reused for the next frames while the
	// request is still queued for the sinks: copy it.
	req.Body = make([]byte, len(body))
	copy(req.Body, body)

	return nil
}

// truncatedBody reports whether the body is shorter than the request's
// Content-Length. A request without a mapped body, or without a valid
// Content-Length (chunked), is never reported.
func truncatedBody(req *mirror.Request) (got, want int64, truncated bool) {
	h, ok := req.Headers["Content-Length"]
	if req.Body == nil || !ok || len(h.Values) == 0 {
		return 0, 0, false
	}
	want, err := strconv.ParseInt(strings.TrimSpace(h.Values[0]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	got = int64(len(req.Body))
	return got, want, got < want
}

func mapMeta(name string) mappingFunc {
	return func(req *mirror.Request, value interface{}) error {
		if req.Meta == nil {
			req.Meta = map[string]*mirror.MetaValue{}
		}

		// haproxy-spoe-go decodes SPOE integers as int32, uint32, int64 and
		// uint64, ipv4/ipv6 as net.IP and binary as []byte.
		switch t := value.(type) {
		case nil:
			// The sample fetch returned nothing: leave the meta unset.
		case string:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_String_{String_: t},
			}
		case []byte:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_String_{String_: string(t)},
			}
		case net.IP:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_String_{String_: t.String()},
			}
		case int32:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_Int{Int: int64(t)},
			}
		case uint32:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_Int{Int: int64(t)},
			}
		case int64:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_Int{Int: t},
			}
		case uint64:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_Int{Int: int64(t)},
			}
		case bool:
			req.Meta[name] = &mirror.MetaValue{
				Value: &mirror.MetaValue_Bool{Bool: t},
			}

		default:
			return fmt.Errorf("unhandled type for meta %T", value)
		}

		return nil
	}
}

// decodeHeaders decodes the req.hdrs_bin sample: a list of name and value
// strings, each prefixed with its length as a SPOE varint, ended by an empty
// name and value.
func decodeHeaders(b []byte) (http.Header, error) {
	res := http.Header{}
	for len(b) > 0 {
		name, n, err := decodeHeaderString(b)
		if err != nil {
			return nil, err
		}
		b = b[n:]

		value, n, err := decodeHeaderString(b)
		if err != nil {
			return nil, err
		}
		b = b[n:]

		if name == "" && value == "" {
			if len(b) != 0 {
				return nil, errors.New("error decoding headers: data after the end marker")
			}
			break
		}

		res.Add(name, value)
	}

	return res, nil
}

func decodeHeaderString(b []byte) (string, int, error) {
	l, n := varint.Uvarint(b)
	if n < 0 || uint64(len(b)-n) < l {
		return "", 0, errors.New("error decoding headers: truncated")
	}
	return string(b[n : n+int(l)]), n + int(l), nil
}
