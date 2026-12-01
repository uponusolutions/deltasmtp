package server_test

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

// counter is an observer counting connections, messages and rejections, e.g.
// for metrics without OpenTelemetry (module otelsmtp records traces and metrics
// with it). Its methods are called concurrently by the connections. The
// embedded NopObserver implements the methods it doesn't need (MessageStart),
// and those added to server.Observer later.
type counter struct {
	server.NopObserver

	connections, accepted, rejectedMessages, rejectedCommands atomic.Int64
}

type startKey struct{}

// ConnStart returns the context of the connection, it is passed back to
// ConnEnd: a value set here, e.g. the start time, is available there.
func (o *counter) ConnStart(ctx context.Context, _ *server.Conn) context.Context {
	o.connections.Add(1)
	return context.WithValue(ctx, startKey{}, time.Now())
}

func (*counter) ConnEnd(ctx context.Context, c *server.Conn, err error) {
	if start, ok := ctx.Value(startKey{}).(time.Time); ok {
		log.Printf("connection of %s ended after %v: %v", c.Hostname(), time.Since(start), err)
	}
}

func (*counter) ConnRefused(_ context.Context, c *server.Conn, err error) {
	log.Printf("refused %s: %v", c.Conn().RemoteAddr(), err)
}

func (o *counter) MessageEnd(_ context.Context, _ *server.Conn, size int64, transfer time.Duration, err error) {
	if err != nil {
		o.rejectedMessages.Add(1)
		return
	}
	o.accepted.Add(1)
	log.Printf("accepted a message of %d bytes, received in %v", size, transfer)
}

func (o *counter) Rejected(_ context.Context, _ *server.Conn, cmd string, reply *deltasmtp.StatusError) {
	o.rejectedCommands.Add(1)
	log.Printf("rejected %s: %v", cmd, reply)
}

// A server with an observer of its connections, messages and rejections.
func ExampleWithObserver() {
	s := server.New(
		server.WithBackend(&Backend{}),
		server.WithAddr("localhost:1025"),
		server.WithObserver(&counter{}),
	)
	if err := s.ListenAndServe(context.Background()); err != nil {
		log.Fatal(err)
	}
}
