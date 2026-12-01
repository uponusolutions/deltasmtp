# Agent guidelines

## Checks

- `make race` runs all tests with the race detector, `make lint` runs golangci-lint.
  Both must pass before a change is done.

## Performance

- The goal is to increase performance and reduce allocations. A change must not
  make the client, mailer or server slower or allocate more, and saving
  allocations or bytes (e.g. keeping a struct in its allocation size class) is
  worth some extra code.
- `TestMailerAllocs` (`benchmark/allocs_test.go`) guards the allocations per
  mail: only ever lower its limits. Compare benchmarks before and after a change
  on a hot path (`make bench`, `benchstat`).
- Optional features (e.g. observers) cost nothing when unused: a nil check, no
  allocation.

## Observers and OpenTelemetry

- `client`, `mailer` and `server` have an `Observer` interface (`WithObserver`).
  An unset observer costs a nil check only: keep the hooks behind
  `if observer != nil`, never allocate or compute their arguments without one.
- A `…Start` method returns the context used for what it observes, the server,
  client or mailer passes exactly that context to the matching `…End` method
  (e.g. `Conn.observed`). Implementations may rely on it.
- `otelsmtp/` is a separate module with its own `go.mod`, so deltasmtp has no
  OpenTelemetry dependency. Don't import OpenTelemetry outside of it. It uses
  only the OpenTelemetry API, the SDK only in its tests. `make race` and
  `make lint` cover it.
- `examples/otel/` is a module of its own as well (replacing deltasmtp and
  otelsmtp with the repository): the runnable example with the SDK and
  exporters, neither deltasmtp nor otelsmtp depend on them.
- `otelsmtp/go.mod` replaces deltasmtp with the repository. A release tags
  deltasmtp first, then requires that version in `otelsmtp/go.mod` and tags
  `otelsmtp/vX.Y.Z`.
- Attribute values of metrics are bounded (e.g. unknown commands are `_OTHER`),
  addresses and message content are never recorded.
- Deliberate size optimizations, don't "simplify" them: `client.Config.observer`
  and `mailer.additionalConfig.observer` are pointers to the interface,
  `mailer.additionalConfig.maxTransactions` and `Mailer.transactions` are
  `int32` next to a smaller field. They keep `client.Client`, `mailer.Mailer` and
  `mailer.Config` in their allocation size classes.
- Not observed as a send, by decision: `mailer.Verify` (its connections are).
- The observer interfaces grow by new methods, each package has a
  `NopObserver` implementing all of them (add every new method to it, doing
  nothing). `otelsmtp.Telemetry` embeds the three (under aliases, the field
  names would collide), so an older otelsmtp compiles with a newer deltasmtp.
  Keep method names distinct across the three interfaces: an ambiguous
  promoted method would no longer implement the interface.
- `client.session.connected` (when an observed connection was set up, for
  `Observer.Closed`) is a `time.Duration` since a package start time, not a
  `time.Time`: it takes the 8 bytes `pipeliningState.pending` freed as
  `int32`. `Client` is 448 bytes, a size class. Check
  `unsafe.Sizeof(client.Client{})` when adding a field.
- `server.Conn.timer` measures the transfer of a message for
  `Observer.MessageEnd` (allocated once per observed connection), it takes the
  8 bytes `bdatRejected` freed by moving next to `state`: `Conn` is 512 bytes, a
  size class. Check `unsafe.Sizeof(server.Conn{})` when adding a field.

## Options and defaults

- Default option values are written inline where the defaults are created
  (`client.DefaultConfig()`, `server.New()`), each with a short comment explaining
  the value (e.g. the RFC it comes from). Do not add `Default*` constants for them.
- The `With…` option doc comment states the default value ("Defaults to 5 minutes")
  and what zero means.
- Limits and timeouts are bounded by default; a zero (or negative) value disables them.
- Tests assert the literal default values.

## RFC design decisions

Deliberate choices, don't report them as RFC issues or change them:

- VRFY only accepts a mailbox (`<user@domain>` or `user@domain`). A user name
  (`VRFY smith`, allowed by RFC 5321 section 3.5.1) and `<Postmaster>` are
  rejected with 501, so `VerifySession.Verify` always gets a mailbox.
- RCPT only accepts a mailbox as well: `<Postmaster>` without domain is rejected
  with 501, although RFC 5321 section 4.1.1.3 requires a server to accept it.
  `<Postmaster@domain>` is a normal mailbox, so `Session.Rcpt` always gets one.
- The mailer sends SMTPUTF8 whenever the server supports it, also for an ASCII
  message: raw UTF-8 in a header needs it too (RFC 6532), and a reader can't be
  checked without buffering it.

## API design decisions

Deliberate choices, don't propose changing them:

- `Mailer.SendAdvanced` takes the recipients and their options as parallel
  slices (`rcpts []string`, `rcptsOptions []*deltasmtp.RcptOptions`), not as a
  `[]Recipient`. `Response.Rcpts` and `Failure.Rcpts` share the caller's
  `[]string` without copying; a struct slice would cost an allocation per
  transaction for them and one more in `Send` to convert its `[]string`.
- Duplicate recipients are the caller's problem: the mailer doesn't remove
  them, and the `Report` may list a duplicate only once (recipients are matched
  by value, e.g. in `acceptedRcpts`). Don't add deduplication or report it as a
  bug, it would cost a map or a copy per mail.

## Internationalized domains

- `internal/idn` converts non-ASCII domains to A-labels with
  `golang.org/x/net/idna` (lookup profile), for DNS (`resolve`), dialing and TLS
  server names (`client`), and MAIL/RCPT/VRFY when the server lacks SMTPUTF8.
  Keep the ASCII fast path: an ASCII name is returned unchanged without
  allocating (`TestASCIINoAllocs`). Reports keep the caller's strings.

## Releases

- There is no `CHANGELOG.md`: changes are documented in the GitHub releases.
  Don't add a changelog file to the repository.
