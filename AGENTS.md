# Agent guidelines

## Checks

- `make race` runs all tests with the race detector, `make lint` runs golangci-lint.
  Both must pass before a change is done.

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

## Releases

- There is no `CHANGELOG.md`: changes are documented in the GitHub releases.
  Don't add a changelog file to the repository.
