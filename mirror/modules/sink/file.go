package sink

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/expr"
	"github.com/criteo/traffic-mirroring/mirror/registry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	log "github.com/sirupsen/logrus"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	FileName = "sink.file"
)

var (
	writtenTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "file_written_bytes_total",
		Help: "The total number of bytes written by the module",
	}, []string{"module"})

	// Same field names and enum values as the encoding/json output this
	// module used to write, so existing readers keep working.
	jsonMarshaler = protojson.MarshalOptions{
		UseProtoNames:  true,
		UseEnumNumbers: true,
	}
)

func init() {
	registry.Register(FileName, NewFile)
}

type metricsWriter struct {
	name  string
	inner io.Writer
}

func (m metricsWriter) Write(b []byte) (int, error) {
	n, err := m.inner.Write(b)
	writtenTotal.WithLabelValues(m.name).Add(float64(n))
	return n, err
}

type FileConfig struct {
	Path       *expr.StringExpr `json:"path,omitempty"`
	Format     string           `json:"format,omitempty"`
	BufferSize int              `json:"buffer_size,omitempty"`
}

type File struct {
	ctx *mirror.ModuleContext
	cfg FileConfig

	file *os.File
	f    *bufio.Writer
	out  chan *mirror.Request

	encoder func(w io.Writer, req *mirror.Request) error

	protoBuf     []byte
	protoSizeBuf []byte
}

func NewFile(ctx *mirror.ModuleContext, cfg []byte) (mirror.Module, error) {
	c := FileConfig{}
	err := json.Unmarshal(cfg, &c)
	if err != nil {
		return nil, err
	}

	if c.Path == nil {
		return nil, errors.New("path is required")
	}
	// The path used to be evaluated on the first request only, so a
	// templated path wrote every request to the file named after the first
	// one.
	if !c.Path.Static() {
		return nil, errors.New("path must not depend on the request")
	}

	mod := &File{
		ctx: ctx,
		cfg: c,
		out: make(chan *mirror.Request),
	}

	err = mod.init()
	if err != nil {
		return nil, err
	}

	return mod, nil
}

func (m *File) Context() *mirror.ModuleContext {
	return m.ctx
}

func (m *File) Children() [][]mirror.Module {
	return nil
}

func (m *File) Output() <-chan *mirror.Request {
	return m.out
}

func (m *File) SetInput(c <-chan *mirror.Request) {
	go func() {
		for r := range c {
			m.ctx.HandledRequest()
			err := m.encoder(m.f, r)
			if err != nil {
				log.Errorf("%s: %s", FileName, err)
			}
		}
		err := m.f.Flush()
		if err != nil {
			log.Errorf("%s: %s", FileName, err)
		}
		err = m.file.Close()
		if err != nil {
			log.Errorf("%s: %s", FileName, err)
		}
		close(m.out)
	}()
}

func (m *File) writeJSON(w io.Writer, req *mirror.Request) error {
	b, err := jsonMarshaler.Marshal(req)
	if err != nil {
		return err
	}

	_, err = w.Write(append(b, '\n'))
	return err
}

func (m *File) writeProto(w io.Writer, req *mirror.Request) error {
	var err error
	m.protoBuf, err = proto.MarshalOptions{}.MarshalAppend(m.protoBuf[:0], req)
	if err != nil {
		return err
	}

	n := binary.PutUvarint(m.protoSizeBuf, uint64(len(m.protoBuf)))

	_, err = w.Write(m.protoSizeBuf[:n])
	if err != nil {
		return err
	}

	_, err = w.Write(m.protoBuf)
	if err != nil {
		return err
	}

	return nil
}

func (m *File) init() error {
	switch m.cfg.Format {
	case "proto":
		m.encoder = m.writeProto
	case "json":
		m.encoder = m.writeJSON
	default:
		return fmt.Errorf("unknown format %q", m.cfg.Format)
	}

	path, err := m.cfg.Path.Eval(&mirror.Request{})
	if err != nil {
		return err
	}

	// Append rather than write from offset 0: both formats are streams of
	// records, so a restart adds to the file instead of overwriting its
	// beginning and leaving the tail of the previous run. The file holds
	// whole requests, cookies and authorization headers included: keep it
	// readable by its owner only.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}

	if m.cfg.BufferSize == 0 {
		m.cfg.BufferSize = 1024
	}

	m.file = f
	m.f = bufio.NewWriterSize(metricsWriter{
		name:  m.ctx.Name,
		inner: f,
	}, m.cfg.BufferSize)
	m.protoSizeBuf = make([]byte, binary.MaxVarintLen64)

	return nil
}
