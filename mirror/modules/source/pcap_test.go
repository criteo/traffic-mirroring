package source

import (
	"net"
	"sort"
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/stretchr/testify/require"
)

type tcpConn struct {
	srcPort uint16
	seq     uint32
}

func (c *tcpConn) packet(t *testing.T, syn bool, payload string) gopacket.Packet {
	ip := &layers.IPv4{
		Version:  4,
		TTL:      64,
		Protocol: layers.IPProtocolTCP,
		SrcIP:    net.IPv4(10, 0, 0, 1),
		DstIP:    net.IPv4(10, 0, 0, 2),
	}
	tcp := &layers.TCP{
		SrcPort: layers.TCPPort(c.srcPort),
		DstPort: 80,
		Seq:     c.seq,
		SYN:     syn,
		ACK:     !syn,
		Window:  65535,
	}
	require.NoError(t, tcp.SetNetworkLayerForChecksum(ip))

	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
	require.NoError(t, gopacket.SerializeLayers(buf, opts, ip, tcp, gopacket.Payload(payload)))

	if syn {
		c.seq++
	} else {
		c.seq += uint32(len(payload))
	}

	p := gopacket.NewPacket(buf.Bytes(), layers.LayerTypeIPv4, gopacket.Default)
	p.Metadata().Timestamp = time.Now()
	return p
}

func TestPCapReassemblesConcurrentConnections(t *testing.T) {
	m := &PCap{ctx: &mirror.ModuleContext{}, out: make(chan *mirror.Request, 10)}

	a := &tcpConn{srcPort: 40000, seq: 1000}
	b := &tcpConn{srcPort: 40001, seq: 5000}

	synA, synB := a.packet(t, true, ""), b.packet(t, true, "")
	a1 := a.packet(t, false, "GET /a?x=1 HTTP/1.1\r\nHost: www.example.com\r\n")
	b1 := b.packet(t, false, "POST /b HTTP/1.1\r\nHost: b.example.com\r\nContent-Length: 3\r\n\r\n")
	a2 := a.packet(t, false, "User-Agent: test\r\n\r\n")
	b2 := b.packet(t, false, "HEY")

	// Interleaved connections, a retransmitted segment and an out-of-order
	// one: the old single-buffer reader mixed them up.
	packets := make(chan gopacket.Packet, 10)
	for _, p := range []gopacket.Packet{synA, synB, b1, a2, a1, b2, a1} {
		packets <- p
	}
	close(packets)

	m.assemble(packets)

	got := []*mirror.Request{}
	timeout := time.After(2 * time.Second)
	for len(got) < 2 {
		select {
		case r := <-m.out:
			got = append(got, r)
		case <-timeout:
			t.Fatalf("got %d requests, expected 2", len(got))
		}
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Path < got[j].Path })

	require.Equal(t, mirror.Method_GET, got[0].Method)
	require.Equal(t, "/a?x=1", got[0].Path)
	require.Equal(t, mirror.HTTPVersion_HTTP1_1, got[0].HttpVersion)
	require.Equal(t, []string{"www.example.com"}, got[0].Headers["Host"].Values)
	require.Equal(t, []string{"test"}, got[0].Headers["User-Agent"].Values)

	require.Equal(t, mirror.Method_POST, got[1].Method)
	require.Equal(t, "/b", got[1].Path)
	require.Equal(t, []string{"b.example.com"}, got[1].Headers["Host"].Values)
	require.Equal(t, "HEY", string(got[1].Body))
}

func TestPCapConfigErrors(t *testing.T) {
	for _, cfg := range []string{`{"port": 80}`, `{"interface": "lo"}`, `{"interface": "lo", "port": "80"}`} {
		_, err := NewPCap(&mirror.ModuleContext{}, []byte(cfg))
		require.Error(t, err, cfg)
	}
}
