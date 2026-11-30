package source

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/registry"
	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/google/gopacket/pcap"
	"github.com/google/gopacket/tcpassembly"
	"github.com/google/gopacket/tcpassembly/tcpreader"
	log "github.com/sirupsen/logrus"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	PCapName = "source.pcap"

	// Streams with no packet for this long are flushed and closed.
	pcapStreamTimeout = 2 * time.Minute
)

func init() {
	registry.Register(PCapName, NewPCap)
}

type PCapConfig struct {
	Interface string `json:"interface,omitempty"`
	Port      int    `json:"port,omitempty"`
}

type PCap struct {
	cfg PCapConfig
	ctx *mirror.ModuleContext
	out chan mirror.Request
}

func NewPCap(ctx *mirror.ModuleContext, cfg []byte) (mirror.Module, error) {
	mod := &PCap{
		ctx: ctx,
		out: make(chan mirror.Request),
	}

	err := json.Unmarshal(cfg, &mod.cfg)
	if err != nil {
		return nil, err
	}

	if len(mod.cfg.Interface) == 0 {
		return nil, errors.New("interface is required")
	}

	if mod.cfg.Port <= 0 || mod.cfg.Port > 65535 {
		return nil, errors.New("port is required")
	}

	err = mod.start()
	if err != nil {
		return nil, err
	}

	return mod, nil
}

func (m *PCap) Context() *mirror.ModuleContext {
	return m.ctx
}

func (m *PCap) Children() [][]mirror.Module {
	return nil
}

func (m *PCap) Output() <-chan mirror.Request {
	return m.out
}

func (m *PCap) SetInput(c <-chan mirror.Request) {
	log.Fatalf("%s: cannot accept input", PCapName)
}

func (m *PCap) start() error {
	handle, err := pcap.OpenLive(m.cfg.Interface, 65536, true, pcap.BlockForever)
	if err != nil {
		return err
	}

	filter := fmt.Sprintf("tcp and dst port %d", m.cfg.Port)
	err = handle.SetBPFFilter(filter)
	if err != nil {
		return err
	}

	packetSource := gopacket.NewPacketSource(handle, handle.LinkType())
	log.Infof("%s: capturing on %q with filter %q", PCapName, m.cfg.Interface, filter)

	go m.assemble(packetSource.Packets())

	return nil
}

// assemble reassembles the TCP streams of the captured packets and parses
// each stream as its own sequence of HTTP requests. Payloads used to be
// appended to a single buffer in capture order, so concurrent connections,
// retransmissions and out-of-order segments interleaved into garbage.
func (m *PCap) assemble(packets <-chan gopacket.Packet) {
	assembler := tcpassembly.NewAssembler(tcpassembly.NewStreamPool(&httpStreamFactory{m: m}))
	flush := time.NewTicker(pcapStreamTimeout / 2)
	defer flush.Stop()

	for {
		select {
		case packet, ok := <-packets:
			if !ok {
				assembler.FlushAll()
				return
			}

			if packet.NetworkLayer() == nil {
				continue
			}
			tcp, ok := packet.TransportLayer().(*layers.TCP)
			if !ok {
				continue
			}

			assembler.AssembleWithTimestamp(packet.NetworkLayer().NetworkFlow(), tcp, packet.Metadata().Timestamp)
		case <-flush.C:
			assembler.FlushOlderThan(time.Now().Add(-pcapStreamTimeout))
		}
	}
}

type httpStreamFactory struct {
	m *PCap
}

func (f *httpStreamFactory) New(netFlow, tcpFlow gopacket.Flow) tcpassembly.Stream {
	r := tcpreader.NewReaderStream()
	go f.m.readStream(&r)
	return &r
}

func (m *PCap) readStream(r io.Reader) {
	buf := bufio.NewReader(r)
	for {
		req, err := m.readRequest(buf)
		if err == io.EOF {
			return
		}
		if err != nil {
			// Captured mid-request, or not HTTP: give up on this stream.
			log.Debugf("%s: %s", PCapName, err)
			tcpreader.DiscardBytesToEOF(buf)
			return
		}

		m.ctx.HandledRequest()
		m.out <- req
	}
}

func (m *PCap) readRequest(reader *bufio.Reader) (mirror.Request, error) {
	req, err := http.ReadRequest(reader)
	if err != nil {
		return mirror.Request{}, err
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		return mirror.Request{}, err
	}

	method, ok := mirror.Method_value[req.Method]
	if !ok {
		return mirror.Request{}, fmt.Errorf("unknown method %q", req.Method)
	}

	mreq := mirror.Request{
		Time:   timestamppb.Now(),
		Method: mirror.Method(method),
		// RequestURI keeps the query string, which URL.Path dropped.
		Path:    req.RequestURI,
		Body:    body,
		Headers: map[string]*mirror.HeaderValue{},
	}

	switch {
	case req.ProtoMajor == 1 && req.ProtoMinor == 1:
		mreq.HttpVersion = mirror.HTTPVersion_HTTP1_1
	case req.ProtoMajor == 2:
		mreq.HttpVersion = mirror.HTTPVersion_HTTP2
	default:
		mreq.HttpVersion = mirror.HTTPVersion_HTTP1_0
	}

	// http.ReadRequest moves Host out of the header map.
	if req.Host != "" {
		mreq.Headers["Host"] = &mirror.HeaderValue{Values: []string{req.Host}}
	}
	for name, values := range req.Header {
		mreq.Headers[name] = &mirror.HeaderValue{Values: values}
	}

	return mreq, nil
}
