// Command protobuf-example talks to DistCache's protobuf port with typed
// requests: Set with a time to live, Get, Incr, MGet and Delete. It connects to
// 127.0.0.1:6390, or to DISTCACHE_PB_ADDR, and sends AUTH first when
// DISTCACHE_PASSWORD is set.
package main

import (
	"bufio"
	"fmt"
	"log"
	"net"
	"os"

	"google.golang.org/protobuf/encoding/protodelim"

	pb "github.com/rabbicse/distcache/examples/protobuf/go/distcachepb"
)

// client sends one request at a time and reads its reply.
type client struct {
	conn net.Conn
	r    *bufio.Reader
}

// do sends req and returns the reply.
func (c *client) do(req *pb.Request) *pb.Reply {
	if _, err := protodelim.MarshalTo(c.conn, req); err != nil {
		log.Fatal(err)
	}
	reply := new(pb.Reply)
	// MaxSize -1 lifts the 4 MiB default, for large values.
	if err := (protodelim.UnmarshalOptions{MaxSize: -1}).UnmarshalFrom(c.r, reply); err != nil {
		log.Fatal(err)
	}
	return reply
}

func main() {
	addr := os.Getenv("DISTCACHE_PB_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6390"
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	c := &client{conn: conn, r: bufio.NewReader(conn)}

	if password := os.Getenv("DISTCACHE_PASSWORD"); password != "" {
		reply := c.do(&pb.Request{Args: [][]byte{[]byte("AUTH"), []byte(password)}})
		if e, ok := reply.Value.(*pb.Reply_Error); ok {
			log.Fatalf("AUTH failed: %s", e.Error)
		}
	}

	steps := []struct {
		name string
		req  *pb.Request
	}{
		{"Set greeting (60 s)", &pb.Request{Op: &pb.Request_Set{Set: &pb.Set{
			Key: []byte("greeting"), Value: []byte("hello"), TtlMs: 60_000}}}},
		{"Get greeting", &pb.Request{Op: &pb.Request_Get{Get: &pb.Get{Key: []byte("greeting")}}}},
		{"Ttl greeting", &pb.Request{Op: &pb.Request_Ttl{Ttl: &pb.Ttl{Key: []byte("greeting")}}}},
		{"Incr visits", &pb.Request{Op: &pb.Request_Incr{Incr: &pb.Incr{Key: []byte("visits")}}}},
		{"MGet greeting visits missing", &pb.Request{Op: &pb.Request_Mget{Mget: &pb.MGet{
			Keys: [][]byte{[]byte("greeting"), []byte("visits"), []byte("missing")}}}}},
		{"Delete greeting visits", &pb.Request{Op: &pb.Request_Delete{Delete: &pb.Del{
			Keys: [][]byte{[]byte("greeting"), []byte("visits")}}}}},
		// Any other command goes in args.
		{"args: PING", &pb.Request{Args: [][]byte{[]byte("PING")}}},
	}
	for _, s := range steps {
		reply := c.do(s.req)
		if e, ok := reply.Value.(*pb.Reply_Error); ok {
			log.Fatalf("%s: %s", s.name, e.Error)
		}
		fmt.Printf("%-30s %s\n", s.name, show(reply))
	}
}

// show renders a reply for printing.
func show(r *pb.Reply) string {
	switch v := r.Value.(type) {
	case *pb.Reply_SimpleString:
		return string(v.SimpleString)
	case *pb.Reply_BulkString:
		return fmt.Sprintf("%q", v.BulkString)
	case *pb.Reply_Integer:
		return fmt.Sprint(v.Integer)
	case *pb.Reply_Null:
		return "(nil)"
	case *pb.Reply_Array:
		s := "["
		for i, item := range v.Array.Items {
			if i > 0 {
				s += ", "
			}
			s += show(item)
		}
		return s + "]"
	}
	return r.String()
}
