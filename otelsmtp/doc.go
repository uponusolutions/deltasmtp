// Package otelsmtp instruments the client, mailer and server of deltasmtp with
// OpenTelemetry traces and metrics.
//
// A Telemetry implements server.Observer, client.Observer and mailer.Observer,
// a single one can observe any number of servers, mailers and clients:
//
//	tel, err := otelsmtp.New() // the global TracerProvider and MeterProvider
//	srv := server.New(server.WithBackend(backend), server.WithObserver(tel))
//	report, err := mailer.Send(ctx, from, rcpts, eml, mailer.WithObserver(tel))
//
// mailer.WithObserver observes the dial of the client as well, a client used
// on its own takes client.WithObserver. The package only uses the OpenTelemetry
// API, the application chooses the SDK and exporters (see the example).
// otelsmtp is a module of its own, deltasmtp has no dependency on OpenTelemetry.
//
// # Cost
//
// Without an observer deltasmtp has no instrumentation cost: a nil check, no
// allocation. With one, per mail on a reused connection (client and server
// observed, compared with 18 allocations without):
//
//   - no-op providers: 4 more allocations
//   - SDK, trace not sampled: 6 more allocations
//   - SDK, every span recorded: 28 more allocations, mostly of the SDK
//
// A started span costs an allocation for its context (it carries the start
// time to the end), the metrics are recorded with precomputed attribute sets,
// only a failed recipient with a reply code builds one. Attributes of a span
// are only computed if it is recording (sampled).
//
// # Traces
//
//   - smtp.session (server kind): a connection of the server. Its context is
//     passed to Backend.NewSession, so the spans of the session are its
//     children. Every negative reply is the event smtp.rejection (smtp.command,
//     smtp.reply.code). Attributes: network.peer.address, network.peer.port,
//     smtp.tls.implicit, at the end smtp.helo (at most 255 bytes), smtp.tls
//     and smtp.authenticated. The context NewSession returns should be derived
//     from the one it gets: smtp.message and smtp.rejection are added to the
//     session through it, otherwise they end up with the span of that context.
//   - smtp.message: a message received (DATA or BDAT), the parent of the
//     context passed to Session.Data. Attributes: smtp.recipient.count,
//     smtp.message.size, smtp.transfer.duration and smtp.transfer.rate (if
//     Session.Data read the message to its end).
//   - smtp.send (client kind): a mail sent by a Mailer to a server (Mailer.Send or
//     Mailer.SendAdvanced, per server of the package function mailer.Send), the
//     parent of smtp.dial. Attributes: smtp.recipient.count,
//     smtp.recipient.accepted, smtp.recipient.temporary, smtp.recipient.permanent,
//     server.address, server.port, smtp.tls.outcome. Events: smtp.transfer per
//     message written (smtp.message.size, smtp.transfer.duration,
//     smtp.transfer.reply.duration, smtp.transfer.rate), smtp.tls.fallback if
//     SecurityPreferStartTLS went on without TLS. Its status is an error if the
//     mail failed or no recipient was accepted.
//   - smtp.dial: connecting a client, up to the EHLO reply. Of the client kind
//     unless it is a child of smtp.send, which is the client span then.
//     Attributes: server.address, server.port, smtp.tls.implicit, smtp.tls.
//
// A failed span has the status error, described by the reply code and
// enhanced code of a rejection (e.g. "550 5.1.1") or the error.type, never the
// text of the error. Its attributes are error.type (see ErrorType) and, for a
// rejection, smtp.reply.code. The addresses of senders
// and recipients and the content of messages are never recorded, only their
// number and size. SMTP carries no trace context: the spans of client and
// server aren't linked.
//
// # Metrics
//
// Server:
//
//   - smtp.server.active_connections ({connection}): connections being served.
//   - smtp.server.connections.refused ({connection}): connections refused,
//     smtp.refusal.reason ("max_connections", "max_connections_per_ip", "closing",
//     "_OTHER").
//   - smtp.server.connection.duration (s): duration of the connections, error.type.
//   - smtp.server.rejections ({rejection}): negative replies, smtp.command
//     (unknown commands are "_OTHER") and smtp.reply.code. Also the last reply
//     before the server closes the connection (e.g. a message too large).
//   - smtp.server.message.duration (s): receiving a message, the time of
//     Session.Data included, error.type.
//   - smtp.server.message.transfer.duration (s): receiving a message until
//     Session.Data read its end, error.type.
//   - smtp.server.message.transfer.rate (By/s): the size divided by the
//     transfer duration, of messages of at least RateMinSize, error.type.
//   - smtp.server.message.size (By): size of the messages received, error.type.
//   - smtp.server.message.recipients ({recipient}): recipients per message, error.type.
//
// Client:
//
//   - smtp.client.active_connections ({connection}): open connections of the
//     clients and mailers, from the EHLO reply until closed.
//   - smtp.client.connection.duration (s): duration of those connections.
//   - smtp.client.connections ({connection}): connections of the mailers,
//     smtp.tls.outcome ("tls", "plain", "no_starttls", "starttls_failed").
//   - smtp.client.dial.duration (s): connecting, up to the EHLO reply, error.type.
//   - smtp.client.send.duration (s): sending a mail to a server, error.type.
//   - smtp.client.recipients ({recipient}): recipients sent to,
//     smtp.recipient.outcome ("accepted", "temporary", "permanent"), with
//     smtp.reply.code for a rejected one.
//   - smtp.client.message.size (By): size of the messages sent, error.type.
//   - smtp.client.message.transfer.duration (s): sending a message, from its
//     first byte until the reply to it, error.type.
//   - smtp.client.message.reply.duration (s): the part of the transfer waiting
//     for the reply after writing the message: the rest of the data buffered by
//     the system, and the processing of the server. error.type.
//   - smtp.client.message.transfer.rate (By/s): the size divided by the
//     transfer duration, of messages of at least RateMinSize, error.type. It
//     is the rate the message was sent with, at least: the capacity of the
//     link, a throttling server or its processing limit it.
//
// error.type is only set for a failure, the attribute values are bounded: a
// client, a remote server or a backend can't create new time series. A reply
// code that isn't one of RFC 5321 (2xx to 5xx, the second digit 0 to 5) is
// recorded as smtp.reply.code 0. The metrics have no server address
// (a time series per MX host), find a slow server in the traces.
//
// # Wrapping
//
// An observer wrapping Telemetry may return a context derived from the one of a
// …Start method (e.g. with a value of its own) and pass that to the …End method,
// Telemetry finds its own in it, also if the observer calls several Telemetry
// (e.g. with different providers). mailer.WithObserver observes the dial only
// with an observer that implements client.Observer as well: a wrapper of
// Telemetry passed to it should implement both.
//
// # Compatibility
//
// Telemetry embeds the NopObserver of server, client and mailer: a method a
// later deltasmtp adds to an observer does nothing until otelsmtp implements
// it, deltasmtp can be updated without otelsmtp.
//
// # Not observed
//
// mailer.Verify and Mailer.Verifier have no span of their own, their
// connections are observed (smtp.dial, smtp.client.connections).
package otelsmtp
