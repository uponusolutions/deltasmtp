# deltasmtp

[![coverage](https://raw.githubusercontent.com/uponusolutions/deltasmtp/badges/.badges/main/coverage.svg)](https://uponusolutions.github.io/deltasmtp/coverage/)
[![reference](https://pkg.go.dev/badge/github.com/uponusolutions/deltasmtp.svg)](https://pkg.go.dev/github.com/uponusolutions/deltasmtp)

A fast ESMTP client and server library for Go, with a mailer that sends a mail
in a single call.

- **Fast:** tuned hot paths, buffers reused across mails and efficient
  algorithms keep the cost per mail low, see [benchmarks](#benchmarks).
- **Easy to send with:** `mailer.Send` resolves the MX records, delivers to every
  server and reports the result per recipient.
- **Secure by default:** STARTTLS with certificate verification is required
  unless you opt out.
- **Observable:** [OpenTelemetry](#opentelemetry) traces and metrics for the
  client, mailer and server: a span per connection, mail and message,
  metrics for delivery, rejections, TLS and transfer rates. Free when it's
  off, and deltasmtp itself has no OpenTelemetry dependency.
- **Modern ESMTP:** PIPELINING and CHUNKING/BDAT on both sides, SMTPUTF8, DSN,
  REQUIRETLS, DELIVERBY, MT-PRIORITY, RRVS and XOORG, see [extensions](#extensions).
- **International addresses:** domains like `bücher.de` are looked up and
  dialed as A-labels (`xn--bcher-kva.de`) and sent that way to servers without
  SMTPUTF8, see [internationalized domains](#internationalized-domains).
- **Context-aware** client, server and mailer, with structured
  `*deltasmtp.Status` replies and `*deltasmtp.StatusError` rejections.

```sh
go get github.com/uponusolutions/deltasmtp
```

## Quick start

```go
report, err := mailer.Send(ctx, "alice@example.com",
    []string{"bob@example.org", "carol@example.net"}, eml)
```

That is all: no connection handling, no MX lookups, no loop over servers. Try
it without network access, against a local server on 127.0.0.1 that keeps the
mails in memory:

```sh
go run ./examples/local
```

or for real, directly to the MX servers of the recipients or through a relay:

```sh
go run ./examples/send -from alice@example.com bob@example.org
go run ./examples/send -from alice@example.com -relay smtp.example.com:587 \
    -user alice -pass secret bob@example.org
```

and receive mail with a small server that stores every message as a file:

```sh
go run ./examples/server -domain example.org -dir /tmp/mail
```

With traces and metrics, one observer for the mailer and the server:

```go
tel, err := otelsmtp.New() // the global OpenTelemetry providers

report, err := mailer.Send(ctx, from, rcpts, eml, mailer.WithObserver(tel))
srv := server.New(server.WithBackend(backend), server.WithObserver(tel))
```

## Benchmarks

CI runs the benchmarks on every push to `main` and tracks them over time:

- [Comparison with go-smtp](https://uponusolutions.github.io/deltasmtp/dev/compare/):
  deltasmtp and go-smtp sending small and large mails.
- [Benchmark page](https://uponusolutions.github.io/deltasmtp/dev/bench/):
  mailer, client, server and the dot and BDAT codecs.

`make bench-compare` and `make bench` run them locally. See
[Performance](#performance) for where the speed comes from.

## Packages

| Package | Description |
| --- | --- |
| [`deltasmtp`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp) | Shared definitions: `Status`, `StatusError`, `Failure`, `MailOptions`, `RcptOptions`, `VrfyOptions` |
| [`mailer`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/mailer) | High-level client: connection reuse, security, auth, sending to many servers |
| [`client`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/client) | Low-level client, one method per SMTP command |
| [`server`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/server) | SMTP server built around a `Backend`/`Session` pair |
| [`otelsmtp`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/otelsmtp) | OpenTelemetry traces and metrics for client, mailer and server (a separate module) |
| [`resolve`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/resolve) | MX lookup that groups recipients by target server |
| [`tester`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/tester) | Test utilities: fake connections, certificates, local test server |
| [`multireader`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/multireader) | Concatenated message readers that keep `Len` (announced with SIZE) |
| [`sender`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/sender) | BATV/SRS sender parsing |

Runnable [examples](https://github.com/uponusolutions/deltasmtp/tree/main/examples):
[`send`](examples/send/main.go) delivers a mail via MX or a relay,
[`local`](examples/local/main.go) sends to a local test server,
[`server`](examples/server/main.go) receives mail for a domain and stores it,
with STARTTLS and graceful shutdown, [`otel`](examples/otel/main.go) exports the
traces and metrics of a server and a mailer with the OpenTelemetry SDK (a module
of its own). Each package also has short godoc examples.

## Sending mail

`mailer.Send` resolves the MX records for every recipient, groups them by target
server and sends to every server on its own connection, in as many transactions
as its recipient limit requires. The message is a `string`, a `[]byte`, or a
function returning a reader (see below) and is sent in every transaction. Its
lines end with `\r\n`: with DATA a stray `\r` or `\n` is replaced with a space,
like Postfix does against SMTP smuggling.

```go
report, err := mailer.Send(
    ctx,
    "alice@example.com",
    []string{"bob@example.org", "carol@example.net"},
    eml,
)
if err != nil {
    // only failed MX lookups, the other recipients were sent anyway
    log.Printf("mx lookup: %v", err)
}

for _, f := range report.Failures {
    fmt.Printf("failed for %v (retry: %v): %v\n", f.Rcpts, f.Temporary(), f.Error)
}
for _, r := range report.Responses {
    fmt.Printf("accepted for %v: %d %s\n", r.Rcpts, r.Status.Code, r.Status.Text())
}
```

Rejected recipients end up in `Failures` instead of aborting the whole send, so a
partial delivery is still reported as a success for the recipients that were
accepted. A `deltasmtp.Failure` is the same for every failure: a rejection
(`*deltasmtp.StatusError`), a domain without mail server
(`resolve.ErrNoMailServer`), a connection error, and so on. `Temporary` reports
whether a retry may succeed (4xx, connection errors, a done context),
`Permanent` whether it can't (5xx, no mail server, a refusal of the client), and
`report.Err()` joins all failures into one error.

A domain without MX records is delivered to directly if it has a public address
(implicit MX, RFC 5321 section 5.1), not if it is an address literal or has a
loopback or private address. Recipients of a domain without either, or with a
null MX (RFC 7505), are failures as well. `err` is only set if a DNS lookup
failed temporarily, e.g. the DNS server didn't respond: the recipients of that
domain are temporary failures, the others are sent nevertheless. `mailer.WithDNS` sets
the DNS used for the lookups, e.g. a `*net.Resolver` with its own server.

MX records themselves aren't checked, a domain can point them at any host. When
sending to addresses you don't control, refuse internal networks when
connecting, the only check that sees the address actually dialed:

```go
dialer := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
    host, _, _ := net.SplitHostPort(address)
    ip, err := netip.ParseAddr(host)
    if ip = ip.Unmap(); err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
        return fmt.Errorf("refusing to connect to %s", address)
    }
    return nil
}}
refuseInternal := mailer.WithBasic(client.WithDialer(dialer.DialContext))
report, err := mailer.Send(ctx, from, rcpts, eml, refuseInternal)
```

To connect through a proxy, set a dialer with `client.WithDialer`, e.g. the
`DialContext` of a `proxy.ContextDialer` (`golang.org/x/net/proxy`). It opens every
connection, also the plain one `SecurityPreferStartTLS` falls back to, and gets the
server address, which `ServerAddress` reports as well. The dial timeout applies
through its context. Through a proxy the client doesn't see the address the proxy
connects to: refuse internal addresses in the dialer (it gets the server address)
or in the proxy.

```go
socks, err := proxy.SOCKS5("tcp", "proxy.internal:1080", nil, proxy.Direct)
if err != nil {
    return err
}
viaProxy := mailer.WithBasic(client.WithDialer(socks.(proxy.ContextDialer).DialContext))
report, err := mailer.Send(ctx, from, rcpts, eml, viaProxy)
```

For a message that shouldn't be held in memory, pass a function that opens it.
It is called once per transaction, the reader is closed after it and an error
fails the remaining recipients:

```go
report, err := mailer.Send(ctx, from, rcpts, func() (io.ReadCloser, error) {
    return os.Open("mail.eml")
})
```

The default `SecurityStartTLS` also applies to MX delivery, so servers without
STARTTLS or a valid certificate fail. Mail servers use opportunistic TLS among
each other, pass `mailer.WithSecurity(mailer.SecurityPreferStartTLS)` to do the
same.

To relay through a fixed host instead of resolving MX records, pass
`mailer.WithServerAddresses`. A `*mailer.Mailer` keeps its connection open across
calls, which is what you want for a queue runner:

```go
m := mailer.New(
    mailer.WithServerAddresses("mail.example.com:587"),
    mailer.WithSASLClient(sasl.NewPlainClient("", "username", "password")),
)
defer func() { _ = m.Disconnect() }()

report, err := m.Send(ctx, from, rcpts, eml)
```

A `Mailer` sends to one server and takes the same message types as
`mailer.Send`. If the server limits the recipients per transaction (RFC 9422
RCPTMAX), the remaining recipients are sent in further transactions, rejected
recipients don't count against the limit. Servers that don't advertise it (e.g.
Postfix) get at most 100 recipients per transaction (`WithMaxRecipients`), and a
recipient rejected with `452` for too many recipients is sent in the next
transaction. The report has a response per transaction, each reads the message
again. Once the connection has as many transactions as the server allows
(RFC 9422 MAILMAX, otherwise 1000, `WithMaxTransactions`), it is replaced by a
new one, as it is if the server rejects `MAIL` with `421` after earlier
transactions.

By default the mailer requires STARTTLS and verifies the server certificate
(`SecurityStartTLS`), so mail and credentials are never sent unencrypted.
`SecurityTLS` uses implicit TLS (e.g. port 465). `SecurityPreferStartTLS` is
opportunistic: if STARTTLS is missing, rejected or the TLS handshake fails
(including an invalid certificate), it continues over a plain connection and
still authenticates. Only use it without a SASL client, e.g. for delivery to
MX servers that lack a valid certificate.

`WithServerAddressesPrio` takes groups of addresses that are tried in order, and
`SendAdvanced` accepts explicit `MailOptions` and per-recipient `RcptOptions`.

`mailer.Verify` checks recipients without sending a mail, with VRFY or with
RCPT TO in a transaction that is reset afterwards, and reports them like `Send`
does. `Mailer.Verifier` does the same one recipient at a time on an open
connection.

## Running a server

A server is created with functional options and a `Backend` that returns a
`Session` per connection. Every method receives a `context.Context`; `NewSession`
and `Reset` may return a derived one that replaces the session context.

```go
type Backend struct{}

func (*Backend) NewSession(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
    return ctx, &Session{}, nil
}

func (s *Session) Mail(ctx context.Context, from string, opts *deltasmtp.MailOptions) error { ... }
func (s *Session) Rcpt(ctx context.Context, to string, opts *deltasmtp.RcptOptions) error   { ... }

// env holds the sender and the accepted recipients with their options, it is
// only valid until Data returns. The server discards what isn't read.
// The returned queue id ends up in the 250 reply as "OK: queued as <id>".
func (s *Session) Data(ctx context.Context, env *server.Envelope, r func() io.Reader) (string, error) { ... }
```

```go
s := server.New(
    server.WithBackend(&Backend{}),
    server.WithAddr("localhost:1025"),
    server.WithHostname("localhost"),
    server.WithCommandTimeout(10*time.Second),
    server.WithMaxMessageBytes(1024*1024),
    server.WithMaxRecipients(50),
    server.WithEnforceSecureConnection(true),
)

if err := s.ListenAndServe(ctx); err != nil {
    log.Fatal(err)
}
```

Return a `*deltasmtp.StatusError` with a negative (4xx or 5xx) reply from a
session method to reject the command with that reply code, enhanced code and
(multi-line) text, e.g.
`deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user").Err()`;
the session goes on. Any other error from `Mail`, `Rcpt` or `Auth` is logged
through the session logger and answered with a generic temporary failure (e.g.
451 4.0.0 for MAIL), from `Data`, `Verify` or `Reset` it ends the session with
421. A session may implement the optional `server.LoggerSession`,
`server.VerifySession`, `server.AuthSession` and `server.STARTTLSSession`;
without them the server's logger is used, VRFY is answered with 252, no AUTH
mechanism is offered and STARTTLS uses the server's TLS config.
`Conn.Authenticated` reports whether the client succeeded with AUTH; the
identity is known to the session's SASL server.
`VerifySession.Verify` returns a positive `*deltasmtp.Status` to answer VRFY,
`nil` answers 252, a rejection is returned as error. It only receives a mailbox, a user name like `VRFY smith`
(RFC 5321 section 3.5.1) is rejected with 501.

`server.WithEnforceSecureConnection` rejects everything except EHLO, HELO, NOOP,
VRFY, STARTTLS and QUIT until the connection is encrypted (see the option for
the details on RSET and BDAT), and
`server.WithEnforceAuthentication` rejects MAIL until authentication succeeded.

Every address in MAIL FROM, RCPT TO and VRFY is checked by an address
validator before it reaches the session, except the null sender `<>`; a
rejected address gets 553 5.1.7
(MAIL) or 553 5.1.3 (RCPT and VRFY). The default, `server.UTF8Clean`, rejects
addresses with characters that make them look different from what they are,
which RFC 6531 otherwise allows: bidirectional formatting characters, line and
paragraph separators, and zero width space, word joiner and byte order mark.
ASCII addresses are always accepted. `server.WithAddressValidator` replaces the
check (call `server.UTF8Clean` from it to keep the default) and `nil` disables
it.

## OpenTelemetry

Mail problems are hard to see from the outside: a server throttling or
rejecting, a TLS downgrade, a backend that is slow or panics. deltasmtp
reports what its client, mailer and server do as OpenTelemetry traces and
metrics, through the module `github.com/uponusolutions/deltasmtp/otelsmtp`.

| You want to know | Look at |
| --- | --- |
| How many recipients are accepted, deferred or bounced, and why | `smtp.client.recipients` by `smtp.recipient.outcome` and `smtp.reply.code` |
| Which server rejects or throttles your mail | the `smtp.send` spans: `server.address`, recipient counts, the `smtp.transfer` events with the rate |
| Whether mail leaves unencrypted | `smtp.client.connections` by `smtp.tls.outcome` (`no_starttls`, `starttls_failed`) and the `smtp.tls.fallback` event |
| How fast messages move, both ways | `smtp.client.message.transfer.rate`, `smtp.server.message.transfer.rate`, see [slow transfers](#slow-transfers-and-bandwidth) |
| Whether your server is at its limits | `smtp.server.active_connections`, `smtp.server.connections.refused` by reason, `smtp.server.rejections` with `error.type=limit` |
| Who guesses passwords or recipients | `smtp.server.rejections` by `smtp.command` and `smtp.reply.code` (e.g. AUTH 535, RCPT 550) |
| How long your backend takes for a message | `smtp.server.message.duration` minus `smtp.server.message.transfer.duration`; your own spans under `smtp.message` |
| Whether the backend crashes | `error.type=panic` on `smtp.session`, `smtp.message` and the server metrics |
| Whether clients fail TLS (scanners, outdated TLS versions, wrong certificates) | `error.type=tls` on `smtp.server.connection.duration` and `smtp.client.dial.duration` |

### Setup

```sh
go get github.com/uponusolutions/deltasmtp/otelsmtp
```

`otelsmtp` uses only the OpenTelemetry API, the application sets up the SDK and
its exporters as usual, e.g. OTLP:

```go
traceExporter, err := otlptracegrpc.New(ctx)
tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(traceExporter))
metricExporter, err := otlpmetricgrpc.New(ctx)
mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter)))

// Without the options otelsmtp.New uses the global providers (otel.SetTracerProvider).
tel, err := otelsmtp.New(otelsmtp.WithTracerProvider(tp), otelsmtp.WithMeterProvider(mp))
```

One `Telemetry` observes any number of servers, mailers and clients:

```go
// Server: a span per connection and message.
srv := server.New(server.WithBackend(backend), server.WithObserver(tel))

// Mailer: a span per mail and server. It observes the connections of its client as well.
report, err := mailer.Send(ctx, from, rcpts, eml, mailer.WithObserver(tel))
m := mailer.New(mailer.WithServerAddresses("smtp.example.com:587"), mailer.WithObserver(tel))

// Client: only connecting, its commands have no context.
c := client.New(client.WithObserver(tel))
```

The contexts fit into your traces: `smtp.send` is a child of the context passed
to `Send`, and your backend gets the contexts of the server spans, a span started
in `Session.Data` is a child of `smtp.message`:

```go
func (s *session) Data(ctx context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
    ctx, span := tracer.Start(ctx, "store")
    defer span.End()
    return s.store(ctx, r())
}
```

A request of your application sending a mail with the mailer and one with the
client, received by a deltasmtp server, gives these spans (parent > span), from
the runnable [example](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/otelsmtp#pkg-examples) `Example_spansAndMetrics`:

```
- > app (internal)                              your request
app > smtp.send (client)                        the mail of the mailer
smtp.send > smtp.dial (internal)                its connection
app > smtp.dial (client)                        the connection of the client
- > smtp.session (server)                       a connection of the server, twice
smtp.session > smtp.message (internal)          the message received, twice
smtp.message > store (internal)                 your backend storing it, twice
```

SMTP carries no trace context, the spans of client and server aren't linked:
`smtp.session` is always a root span.

### Cost

Without an observer nothing is observed and nothing is spent on it: a nil
check, no allocation, no measurable time; the benchmarks and the allocation
guard `TestMailerAllocs` are unchanged. With one, per mail on a reused
connection, client and server observed (18 allocations without an observer):

| Providers | Allocations | Time |
| --- | --- | --- |
| no-op | +4 | about +6 % |
| SDK, trace not sampled | +6 | about +19 % |
| SDK, every span recorded | +28 | about +65 %, mostly the SDK |

The times are of a small mail over loopback, about 9 µs without an observer, so
roughly 0.5 µs (no-op), 1.5 µs (not sampled) and 5 µs (recorded) of CPU per
mail for client and server together. `cd otelsmtp && go test -bench Send
-benchmem` measures it.

### In production

Under load, with the SDK set up like in production (spans exported in
batches, metrics periodically), 24 cores, client and server in one process on
loopback (`go test -bench Parallel` in `otelsmtp`):

| Mails | Without | Metrics | Metrics, 10 % traces | Metrics, all traces |
| --- | --- | --- | --- | --- |
| small, mails/s | 218 k | 222 k | 254 k | 241 k |
| 128 KiB, mails/s | 22.2 k | 21.3 k (−4 %) | 20.1 k (−10 %) | 19.1 k (−14 %) |

Small mails are bound by syscalls and scheduling, not by the CPU the telemetry
takes, their throughput doesn't drop. With large mails about a tenth of the CPU
goes to recording every span. Nothing is shared between connections but the
SDK's aggregation, no lock is contended, and a soak test (`OTELSMTP_SOAK=2000000
go test -run Soak` in `otelsmtp`: 2 million mails from 64 mailers, all traced)
keeps the heap at 2.5 MiB and the goroutines constant.

Recommended setup:

- **Metrics always:** their cost is small, their attributes are bounded, so
  the time series don't grow with the traffic.
- **Sample the traces**, e.g. `sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0.1))`:
  `smtp.send` follows the sampling of your request, `smtp.session` is a root
  span sampled by the ratio. Recording every span costs the most and loads
  the trace backend with a few spans per mail.
- **Export spans in batches** (`sdktrace.WithBatcher`). Its queue drops spans
  when full instead of blocking (unless `BlockOnQueueFull`), a slow collector
  never slows mail down. Raise `sdktrace.WithMaxQueueSize` (2048) for bursts
  if you need every span.

### Slow transfers and bandwidth

The transfer metrics show the rate a message actually moved with, not the
capacity of the link: whatever is slowest limits it, a server throttling, the
network, or a backend reading slowly.

- **Sending:** `smtp.client.message.transfer.rate` is the size divided by the
  time from the first byte to the reply. `smtp.client.message.reply.duration`
  tells apart a slow transfer from a server processing slowly after the end of
  the message (e.g. scanning it): a long reply wait with a small message is
  processing. Writes end once the data is in the socket buffer of the system, so
  the last part of the transfer (up to several MB) falls into the reply wait.
  The `smtp.transfer` event of `smtp.send` has the rate per message with the
  `server.address`: find the throttling servers in the traces, the metrics
  have no server address (it would be a time series per MX host).
- **Receiving:** `smtp.server.message.transfer.rate` is the size divided by the
  time until `Session.Data` read the end of the message, the difference to
  `smtp.server.message.duration` is the backend after reading.
- Messages under 64 KiB (`otelsmtp.RateMinSize`) aren't in the rate metrics,
  their time is the round trip, not the bandwidth. Their spans have the rate.

### Spans

| Span | Kind | Covers | Attributes |
| --- | --- | --- | --- |
| `smtp.session` | server | a connection of the server; `Backend.NewSession` gets its context, so the spans of the session are its children (return a context derived from it) | `network.peer.address`, `network.peer.port`, `smtp.tls.implicit`, `smtp.helo`, `smtp.tls`, `smtp.authenticated`; event `smtp.rejection` per negative reply |
| `smtp.message` | internal | a message received with DATA or BDAT; `Session.Data` gets its context | `smtp.recipient.count`, `smtp.message.size`, `smtp.transfer.duration`, `smtp.transfer.rate` |
| `smtp.send` | client | a mail sent by a `Mailer` to a server, per server of `mailer.Send` | `smtp.recipient.count`, `.accepted`, `.temporary`, `.permanent`, `server.address`, `server.port`, `smtp.tls.outcome`; event `smtp.transfer` per transaction (size, durations, rate), event `smtp.tls.fallback` |
| `smtp.dial` | client, internal under `smtp.send` | connecting, up to the EHLO reply, a child of `smtp.send` | `server.address`, `server.port`, `smtp.tls.implicit`, `smtp.tls` |

A failed span has the status error, `error.type` and for a rejection
`smtp.reply.code`. `error.type` is one of `smtp_reply`, `reset` (a BDAT
transfer ended with RSET or QUIT), `limit`, `panic`, `tls` (a failed TLS
handshake or certificate), `timeout`, `canceled`, `connection_closed` and
`_OTHER`, see `otelsmtp.ErrorType`. SMTP carries no trace context, the spans of client and
server aren't linked.

### Metrics reference

Server (`server.WithObserver`):

| Metric | Unit | Attributes |
| --- | --- | --- |
| `smtp.server.active_connections` | `{connection}` | |
| `smtp.server.connections.refused` | `{connection}` | `smtp.refusal.reason`: `max_connections`, `max_connections_per_ip`, `closing`, `_OTHER` |
| `smtp.server.connection.duration` | `s` | `error.type` |
| `smtp.server.rejections` | `{rejection}` | `smtp.command`, `smtp.reply.code`; also the last reply before the server closes the connection (message too large, too many errors, timeout, panic) |
| `smtp.server.message.duration` | `s` | `error.type`, includes `Session.Data` |
| `smtp.server.message.transfer.duration` | `s` | `error.type`, until `Session.Data` read the end of the message |
| `smtp.server.message.transfer.rate` | `By/s` | `error.type`, messages of at least 64 KiB |
| `smtp.server.message.size` | `By` | `error.type` |
| `smtp.server.message.recipients` | `{recipient}` | `error.type` |

Client (`mailer.WithObserver`, `client.WithObserver` for the connections):

| Metric | Unit | Attributes |
| --- | --- | --- |
| `smtp.client.active_connections` | `{connection}` | open connections of the clients and mailers |
| `smtp.client.connection.duration` | `s` | from the EHLO reply until the connection is closed |
| `smtp.client.connections` | `{connection}` | `smtp.tls.outcome`: `tls`, `plain` (as configured), `no_starttls`, `starttls_failed` |
| `smtp.client.dial.duration` | `s` | `error.type` |
| `smtp.client.send.duration` | `s` | `error.type` |
| `smtp.client.recipients` | `{recipient}` | `smtp.recipient.outcome`: `accepted`, `temporary`, `permanent`; `smtp.reply.code` of a rejection |
| `smtp.client.message.size` | `By` | `error.type` |
| `smtp.client.message.transfer.duration` | `s` | `error.type`, from the first byte until the reply |
| `smtp.client.message.reply.duration` | `s` | `error.type`, the wait for the reply after writing, part of the transfer |
| `smtp.client.message.transfer.rate` | `By/s` | `error.type`, messages of at least 64 KiB |

`error.type` is `smtp_reply`, `reset` (BDAT ended by RSET or QUIT), `limit` (the
client exceeded a limit of the server), `panic`, `timeout`, `canceled`,
`connection_closed` or `_OTHER`, and missing on success. All attribute values
are bounded (an unknown command is `_OTHER`, none is `""`), a client can't create new time
series. The addresses of senders and recipients and the content of messages
are never recorded.

### Own observers

The observer interfaces (`server.Observer`, `client.Observer`,
`mailer.Observer`) can be implemented for any other system, see the example of
`server.WithObserver`. Each `…Start` method returns a context, which is used
for what it observes (e.g. passed to `Backend.NewSession` or `Session.Data`)
and passed back to the matching `End` method: a value set at the start, like
the start time, is available at the end. The methods are called on the
goroutine of the connection or mailer and must not keep their arguments.
`client.Observer.Closed` reports when a connection closes and how long it was
open.

Methods may be added to the interfaces: embed the `NopObserver` of the package
in your implementation, it implements the methods you don't need and those
added later, so your observer keeps compiling:

```go
type rejections struct {
    server.NopObserver // ConnStart, MessageEnd, … do nothing
    count atomic.Int64
}

func (r *rejections) Rejected(context.Context, *server.Conn, string, *deltasmtp.StatusError) {
    r.count.Add(1)
}
```

`mailer.Verify` has no span of its own, only its connections are observed.

## Extensions

| Extension | RFC | Client | Server |
| --- | --- | --- | --- |
| PIPELINING | [2920](https://tools.ietf.org/html/rfc2920) | yes | always |
| 8BITMIME | [6152](https://tools.ietf.org/html/rfc6152) | yes | always |
| ENHANCEDSTATUSCODES | [2034](https://tools.ietf.org/html/rfc2034) | yes | always |
| SIZE | [1870](https://tools.ietf.org/html/rfc1870) | yes | always |
| STARTTLS | [3207](https://tools.ietf.org/html/rfc3207) | yes | with TLS config |
| AUTH | [4954](https://tools.ietf.org/html/rfc4954) | yes | via [go-sasl](https://github.com/uponusolutions/go-sasl) |
| CHUNKING / BDAT | [3030](https://tools.ietf.org/html/rfc3030) | yes | yes |
| BINARYMIME | [3030](https://tools.ietf.org/html/rfc3030) | yes | opt-in |
| SMTPUTF8 | [6531](https://tools.ietf.org/html/rfc6531) | yes | opt-in |
| DSN | [3461](https://tools.ietf.org/html/rfc3461) | yes | opt-in |
| REQUIRETLS | [8689](https://tools.ietf.org/html/rfc8689) | yes | opt-in |
| RRVS | [7293](https://tools.ietf.org/html/rfc7293) | yes | opt-in |
| DELIVERBY | [2852](https://tools.ietf.org/html/rfc2852) | yes | opt-in |
| MT-PRIORITY | [6710](https://tools.ietf.org/html/rfc6710) | yes | opt-in |
| LIMITS (MAILMAX, RCPTMAX) | [9422](https://tools.ietf.org/html/rfc9422) | parsed, respected by the mailer | with max transactions / recipients |
| XOORG | non-standard | yes | opt-in |

Server-side extensions marked opt-in are advertised only when enabled, because
advertising one is a promise the backend has to keep. CHUNKING is on by default:
BDAT reaches `Session.Data` like DATA, so the backend needs no support for it;
`server.WithEnableCHUNKING(false)` turns it off. XOORG carries the accepted domain used by
Exchange Online outgoing connectors.

### Internationalized domains

A non-ASCII domain (an IDN, e.g. `bob@bücher.de`) has an ASCII form of
A-labels (`bob@xn--bcher-kva.de`, RFC 5890). deltasmtp converts it with
[`golang.org/x/net/idna`](https://pkg.go.dev/golang.org/x/net/idna) (UTS #46
lookup profile: lower case, normalized, validated):

- `resolve` (and `mailer.Send`) looks up the MX records of the A-labels.
  Recipients of `bücher.de`, `BÜCHER.de` and `xn--bcher-kva.de` share one lookup.
  An invalid domain (e.g. `ü-.de`) fails permanently with `resolve.ErrInvalidDomain`.
- `client.Dial` dials a host like `mail.bücher.de` as A-labels, TLS verifies the
  certificate for them.
- MAIL, RCPT and VRFY send the domain as A-labels if the server doesn't support
  SMTPUTF8, an invalid one is refused (`client.ErrRefused`). With SMTPUTF8, which
  the mailer always uses when it's offered, the address is sent unchanged.
- A non-ASCII local part (`jörg@…`) has no ASCII form: it needs SMTPUTF8, a
  server without it rejects the address.

ASCII names, nearly all, are passed through without conversion or allocation.
Reports always contain the recipients as you passed them.

## Performance

The hot paths are the dot and BDAT readers and writers, which stream without
copying the whole message into memory. The client picks BDAT over DATA when the
server advertises CHUNKING; `client.WithEnableCHUNKING` turns BDAT on or off and
`client.WithChunkingBufferSize` (2 MiB by default, 0 disables buffering) controls
how messages of unknown size are coalesced into chunks. Pipelining removes a
round trip per command in both the mailer and the server; the client uses it
whenever the server advertises PIPELINING, `client.WithEnablePIPELINING(false)` turns
it off.

Every mail is guarded against more allocations (`TestMailerAllocs`), and
optional features cost nothing when unused, e.g. the
[observers](#opentelemetry) are a nil check.

A message of known size (anything with a `Len() int`, such as
`*strings.Reader` or `*bytes.Reader`) is announced with SIZE and sent as a
single BDAT chunk, without dot-stuffing on either side. See
[benchmarks](#benchmarks) for the numbers.

## Differences from emersion/go-smtp

deltasmtp started as a fork of go-smtp and has since been detached from it.
The API is not compatible with upstream. The notable changes:

- **Split into packages.** Client, server, mailer, MX resolution and test helpers
  live in their own packages instead of a single `smtp` package.
- **Functional options.** `server.New(server.With...)` and
  `client.New(client.With...)` replace exported struct fields, so configuration
  cannot be mutated while a server is running.
- **Contexts everywhere.** Every `Backend` and `Session` method takes a
  `context.Context`, and `NewSession`/`Reset` can return a derived context that
  the rest of the session uses.
- **`Session.Data` takes `func() io.Reader`** and returns a queue id, which makes
  it possible to skip reading the body and to report an identifier back to the
  client.
- **Structured errors and logging.** Replies are `*deltasmtp.Status` values with
  multi-line support. Rejections are `*deltasmtp.StatusError`: returned by a
  session to reject a command, and by the client for every unexpected reply.
  Each session can provide its own `*slog.Logger`.
- **More extensions.** Client CHUNKING/BDAT and XOORG are supported in addition to what upstream offers.
- **Pipelining on both sides**, enabled by default in the client.
- **The mailer**, which resolves MX records, sends to several servers per call
  and reports per-recipient failures.
- **No LMTP.** Upstream supports LMTP; deltasmtp does not.

deltasmtp builds on the work of go-smtp and its contributors, and we are
grateful for it. go-smtp is mature, widely used and well maintained. Choose it
if you need LMTP or an API that has been stable for years. deltasmtp is younger
and its API still changes. It exists because we needed more performance and
proprietary extensions such as XOORG, which are out of scope for go-smtp.

## Relationship with net/smtp

The Go standard library provides an SMTP client implementation in `net/smtp`.
However `net/smtp` is frozen: it's not getting any new features. deltasmtp provides
a server implementation and a number of client improvements.

## Development

```sh
make test    # go test ./...
make race    # tests with -race
make cover   # coverage profile and HTML report
make lint    # golangci-lint and gopls check
make bench   # benchmarks in benchmark/, BENCH=... TIME=... to narrow them down
make bench-compare # comparison with go-smtp (separate module in benchmark/compare)
make stats   # benchstat over .bench/*.txt
```

`make race` and `make lint` include `otelsmtp`, a module of its own with a
`replace` of deltasmtp to the repository. To release it, tag deltasmtp first
(`vX.Y.Z`), then require that version in `otelsmtp/go.mod` (the `replace` only
applies inside the repository) and tag `otelsmtp/vX.Y.Z`.

`.devcontainer/` holds a development container for [Devsy](https://devsy.sh)
with everything above (Go 1.27.4 on Debian, gcc for the race detector, the
tools of `go.tool.mod`). The developer has no root: no sudo, no setuid
binaries, no capabilities. There is no ssh client and `SSH_AUTH_SOCK` is
cleared, push from the host. SSH agent forwarding is a client setting, turn it
off once (check the option names with `devsy context options`):

```sh
devsy context set-options -o SSH_AGENT_FORWARDING=false
```

## Licence

MIT
