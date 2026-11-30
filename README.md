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
- **Modern ESMTP:** PIPELINING and CHUNKING/BDAT on both sides, SMTPUTF8, DSN,
  REQUIRETLS, DELIVERBY, MT-PRIORITY, RRVS and XOORG, see [extensions](#extensions).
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
| [`resolve`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/resolve) | MX lookup that groups recipients by target server |
| [`tester`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/tester) | Test utilities: fake connections, certificates, local test server |
| [`multireader`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/multireader) | Concatenated message readers that keep `Len` (announced with SIZE) |
| [`sender`](https://pkg.go.dev/github.com/uponusolutions/deltasmtp/sender) | BATV/SRS sender parsing |

Runnable [examples](https://github.com/uponusolutions/deltasmtp/tree/main/examples):
[`send`](examples/send/main.go) delivers a mail via MX or a relay,
[`local`](examples/local/main.go) sends to a local test server,
[`server`](examples/server/main.go) receives mail for a domain and stores it,
with STARTTLS and graceful shutdown. Each package also has short godoc examples.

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
refuseInternal := mailer.WithBasic(client.WithDialControl(
    func(_, address string, _ syscall.RawConn) error {
        host, _, _ := net.SplitHostPort(address)
        ip, err := netip.ParseAddr(host)
        if ip = ip.Unmap(); err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
            return fmt.Errorf("refusing to connect to %s", address)
        }
        return nil
    },
))
report, err := mailer.Send(ctx, from, rcpts, eml, refuseInternal)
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

## Performance

The hot paths are the dot and BDAT readers and writers, which stream without
copying the whole message into memory. The client picks BDAT over DATA when the
server advertises CHUNKING; `client.WithEnableCHUNKING` turns BDAT on or off and
`client.WithChunkingBufferSize` (2 MiB by default, 0 disables buffering) controls
how messages of unknown size are coalesced into chunks. Pipelining removes a
round trip per command in both the mailer and the server; the client uses it
whenever the server advertises PIPELINING, `client.WithEnablePIPELINING(false)` turns
it off.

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
