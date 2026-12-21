package egress_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
)

// fakeDNS is a resolver that answers every A query with addrs, in order,
// and every other query with no records.
func fakeDNS(addrs ...string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go answer(server, addrs)
		return client, nil
	}}
}

// answer serves DNS over TCP framing on conn, which is what the Go resolver
// speaks on a conn that isn't a PacketConn.
func answer(conn net.Conn, addrs []string) {
	defer conn.Close()
	for {
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, q); err != nil || len(q) < 12 {
			return
		}
		end := 12
		for end < len(q) && q[end] != 0 {
			end += int(q[end]) + 1
		}
		end += 5 // the root label, QTYPE and QCLASS
		if end > len(q) {
			return
		}
		question := q[12:end]
		qtype := binary.BigEndian.Uint16(question[len(question)-4:])
		var answers [][]byte
		if qtype == 1 {
			for _, a := range addrs {
				ip := netip.MustParseAddr(a).As4()
				rr := []byte{0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4}
				answers = append(answers, append(rr, ip[:]...))
			}
		}
		msg := []byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, byte(len(answers)), 0, 0, 0, 0}
		msg = append(msg, question...)
		for _, rr := range answers {
			msg = append(msg, rr...)
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(len(msg)))
		if _, err := conn.Write(append(out, msg...)); err != nil {
			return
		}
	}
}
