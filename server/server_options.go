package server

import (
	"crypto/tls"
	"log/slog"
	"time"

	"github.com/uponusolutions/deltasmtp"
)

// Option is an option for the server.
type Option func(*Server)

// WithLogger sets the logger of the server, a LoggerSession can replace it per
// session. Defaults to slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(s *Server) {
		s.logger = logger
	}
}

// WithBackend sets the backend that creates a session per connection. It is
// required, Serve returns an error without one.
func WithBackend(backend Backend) Option {
	return func(s *Server) {
		s.backend = backend
	}
}

// WithAddressValidator sets a function which is called for every mailbox
// (MAIL FROM, RCPT TO and VRFY) after it has been parsed and checked for
// SMTPUTF8, before it is passed to the session. The null reverse-path "<>" of
// MAIL FROM is no address and is not validated.
//
// A non-nil error rejects the command. A *deltasmtp.StatusError with a negative reply is
// sent to the client as it is, any other error results in 553 5.1.7 (MAIL) or
// 553 5.1.3 (RCPT and VRFY). A rejected recipient is not counted.
//
// The addresses are in the canonical form returned by the parser. To keep
// the default check, call UTF8Clean from a custom validator.
// Defaults to UTF8Clean, nil disables the check.
func WithAddressValidator(validator func(addr string) error) Option {
	return func(s *Server) {
		s.addressValidator = validator
	}
}

// WithNetwork sets the network Listen listens on, e.g. "tcp" or "unix".
// Defaults to "tcp".
func WithNetwork(network string) Option {
	return func(s *Server) {
		s.network = network
	}
}

// WithCommandTimeout sets the timeout for every command line and its reply,
// it covers waiting for the command as well as writing the reply.
// The deadline is renewed lazily, so a timeout fires after 100% to 125% of it.
// DATA and BDAT transfers use the data timeout instead, see WithDataTimeout.
// Defaults to 5 minutes, zero disables the timeout.
func WithCommandTimeout(commandTimeout time.Duration) Option {
	return func(s *Server) {
		s.commandTimeout = commandTimeout
	}
}

// WithDataTimeout sets the timeout for a whole DATA or BDAT transfer.
// For BDAT it covers all chunks until the LAST chunk, including the BDAT
// command lines in between. It also applies when a BDAT chunk is discarded.
// Defaults to 10 minutes, zero disables the timeout (no deadline during the transfer).
func WithDataTimeout(dataTimeout time.Duration) Option {
	return func(s *Server) {
		s.dataTimeout = dataTimeout
	}
}

// WithTLSHandshakeTimeout sets the timeout for the TLS handshake of implicit TLS and STARTTLS.
// Defaults to 30 seconds, zero disables the timeout.
func WithTLSHandshakeTimeout(tlsHandshakeTimeout time.Duration) Option {
	return func(s *Server) {
		s.tlsHandshakeTimeout = tlsHandshakeTimeout
	}
}

// WithMaxMessageBytes sets the max message size. It also limits a BDAT chunk
// that is discarded (e.g. sent without recipients).
// Defaults to 32 MiB, zero (or a negative value) disables the limit.
func WithMaxMessageBytes(maxMessageBytes int64) Option {
	return func(s *Server) {
		s.maxMessageBytes = maxMessageBytes
	}
}

// WithMaxLineLength sets the max length of a command line, and of an AUTH
// response line, without CRLF. Message lines (DATA, BDAT) aren't limited, only
// the message size (WithMaxMessageBytes). Defaults to 12288, zero (or a
// negative value) disables the limit.
func WithMaxLineLength(maxLineLength int) Option {
	return func(s *Server) {
		s.maxLineLength = maxLineLength
	}
}

// WithMaxRecipients sets the max recipients per mail, advertised as
// RFC 9422 RCPTMAX. Only accepted recipients count.
// Defaults to 1000, zero (or a negative value) disables the limit.
func WithMaxRecipients(maxRecipients int) Option {
	return func(s *Server) {
		s.maxRecipients = maxRecipients
	}
}

// WithMaxConnections sets the max concurrent connections.
// Further connections are answered with 421 4.3.2 and closed.
// Defaults to 1000, zero (or a negative value) disables the limit.
func WithMaxConnections(maxConnections int) Option {
	return func(s *Server) {
		s.maxConnections = maxConnections
	}
}

// WithMaxConnectionsPerIP sets the max concurrent connections per remote IP.
// Further connections are answered with 421 4.7.0 and closed, like Postfix
// does for smtpd_client_connection_count_limit.
// Defaults to 10, zero (or a negative value) disables the limit.
func WithMaxConnectionsPerIP(maxConnectionsPerIP int) Option {
	return func(s *Server) {
		s.maxConnectionsPerIP = maxConnectionsPerIP
	}
}

// WithMaxTransactions sets the max transactions per session, every MAIL
// command counts, including rejected ones (RFC 9422 MAILMAX). Further MAIL
// commands are answered with 421 4.7.0 and the connection is closed.
// Defaults to 1000, zero (or a negative value) disables the limit.
func WithMaxTransactions(maxTransactions int) Option {
	return func(s *Server) {
		s.maxTransactions = maxTransactions
	}
}

// WithMaxErrors sets the max rejected commands per session, like Postfix's
// smtpd_hard_error_limit. Every negative reply counts (e.g. a failed AUTH, an
// unknown recipient or a syntax error), an accepted recipient or message
// resets the count. So a client delivering to a list with some stale addresses
// isn't affected, one guessing passwords or recipients is. Not counted are the
// recipients over WithMaxRecipients (452, the client sends them later) and the
// BDAT chunks discarded after a rejected one (pipelined, RFC 3030).
// The rejected AUTH commands are also counted on their own, never reset: an
// accepted recipient between them doesn't allow more password guesses.
// The rejection which reaches the limit is followed by 421 4.7.0 and the
// connection is closed.
// Defaults to 20, zero (or a negative value) disables the limit.
func WithMaxErrors(maxErrors int) Option {
	return func(s *Server) {
		s.maxErrors = maxErrors
	}
}

// WithAddr sets the address Listen listens on. Defaults to ":smtp".
func WithAddr(addr string) Option {
	return func(s *Server) {
		s.addr = addr
	}
}

// WithEnableXOORG advertises the XOORG (Exchange Online) capability and accepts
// the XOORG MAIL parameter. Should be used only if the backend supports it.
// Defaults to false.
func WithEnableXOORG(enableXOORG bool) Option {
	return func(s *Server) {
		s.enableXOORG = enableXOORG
	}
}

// WithEnableBINARYMIME advertises BINARYMIME (RFC 3030) and accepts BODY=BINARYMIME.
// Should be used only if the backend supports it.
// Defaults to false.
func WithEnableBINARYMIME(enableBINARYMIME bool) Option {
	return func(s *Server) {
		s.enableBINARYMIME = enableBINARYMIME
	}
}

// WithEnableREQUIRETLS advertises REQUIRETLS (RFC 8689), also on unencrypted
// connections. Should be used only if the backend supports it.
// Defaults to false.
func WithEnableREQUIRETLS(enableREQUIRETLS bool) Option {
	return func(s *Server) {
		s.enableREQUIRETLS = enableREQUIRETLS
	}
}

// WithEnableCHUNKING sets if CHUNKING (BDAT, RFC 3030) is advertised and
// accepted. BDAT is passed to Session.Data like DATA, so the backend needs no
// support for it. Defaults to true; if disabled, BDAT is rejected.
func WithEnableCHUNKING(enableCHUNKING bool) Option {
	return func(s *Server) {
		s.enableCHUNKING = enableCHUNKING
	}
}

// WithEnableSMTPUTF8 advertises SMTPUTF8 (RFC 6531), without it non-ASCII
// addresses are rejected. Should be used only if the backend supports it.
// Defaults to false.
func WithEnableSMTPUTF8(enableSMTPUTF8 bool) Option {
	return func(s *Server) {
		s.enableSMTPUTF8 = enableSMTPUTF8
	}
}

// WithEnableDSN advertises DSN (RFC 3461) and accepts its RET, ENVID, NOTIFY and
// ORCPT parameters. Should be used only if the backend supports it.
// Defaults to false.
func WithEnableDSN(enableDSN bool) Option {
	return func(s *Server) {
		s.enableDSN = enableDSN
	}
}

// WithImplicitTLS makes Listen accept TLS connections only (RFC 8314), with the
// config of WithTLSConfig.
// Defaults to false.
func WithImplicitTLS(implicitTLS bool) Option {
	return func(s *Server) {
		s.implicitTLS = implicitTLS
	}
}

// WithHostname sets the name of the server used in the greeting and the
// EHLO/HELO reply. Defaults to "localhost".
func WithHostname(hostname string) Option {
	return func(s *Server) {
		s.hostname = hostname
	}
}

// WithTLSConfig sets the TLS config of implicit TLS and STARTTLS. STARTTLS is
// only advertised with a config. Defaults to nil.
func WithTLSConfig(tlsConfig *tls.Config) Option {
	return func(s *Server) {
		s.tlsConfig = tlsConfig
	}
}

// WithEnforceSecureConnection rejects all commands except EHLO, HELO, NOOP,
// VRFY, STARTTLS and QUIT with 530 until the connection is encrypted (implicit
// TLS or STARTTLS). Exceptions: RSET before EHLO/HELO is accepted like without
// the option, and a BDAT chunk is read and discarded and rejected with 503 (502
// if CHUNKING is disabled, see WithEnableCHUNKING).
// Defaults to false.
func WithEnforceSecureConnection(enforceSecureConnection bool) Option {
	return func(s *Server) {
		s.enforceSecureConnection = enforceSecureConnection
	}
}

// WithEnforceAuthentication rejects MAIL until the client authenticated with AUTH,
// the session has to be an AuthSession offering a mechanism.
// Defaults to false.
func WithEnforceAuthentication(enforceAuthentication bool) Option {
	return func(s *Server) {
		s.enforceAuthentication = enforceAuthentication
	}
}

// WithReaderSize sets the size of the read buffer of every connection,
// commands and the message are read through it. Defaults to 32 KiB, zero or negative
// uses 4 KiB.
//
// It is allocated for every connection. A larger buffer means fewer reads for
// a message received with DATA or BDAT.
func WithReaderSize(readerSize int) Option {
	return func(s *Server) {
		s.readerSize = readerSize
	}
}

// WithWriterSize sets the size of the write buffer of every connection, the
// replies are written through it. Defaults to 4 KiB, zero or negative uses 4 KiB.
func WithWriterSize(writerSize int) Option {
	return func(s *Server) {
		s.writerSize = writerSize
	}
}

// WithEnableRRVS advertises RRVS (RFC 7293) capability.
// Should be used only if backend supports it.
// Defaults to false.
func WithEnableRRVS(enableRRVS bool) Option {
	return func(s *Server) {
		s.enableRRVS = enableRRVS
	}
}

// WithEnableDELIVERBY advertises DELIVERBY (RFC 2852) capability.
// Should be used only if backend supports it.
// Defaults to false.
func WithEnableDELIVERBY(enableDELIVERBY bool) Option {
	return func(s *Server) {
		s.enableDELIVERBY = enableDELIVERBY
	}
}

// WithMinimumDeliverInSeconds defines the minimum time, with seconds precision, that a client
// may specify in the BY argument with return mode, advertised with DELIVERBY.
// Valid from 1 to 999999999, zero (the default) sets no minimum.
// Only use if DELIVERBY is enabled.
func WithMinimumDeliverInSeconds(minimumDeliverInSeconds int) Option {
	return func(s *Server) {
		s.minimumDeliverInSeconds = minimumDeliverInSeconds
	}
}

// WithEnableMTPRIORITY advertises MT-PRIORITY (RFC 6710) capability.
// Should only be used if backend supports it.
// Defaults to false.
func WithEnableMTPRIORITY(enableMTPRIORITY bool) Option {
	return func(s *Server) {
		s.enableMTPRIORITY = enableMTPRIORITY
	}
}

// WithMTPRIORITYProfile sets the priority profile mapping as defined
// in RFC 6710 section 10.2.
//
// Defaults to deltasmtp.PriorityUnspecified, no specific profile is advertised.
func WithMTPRIORITYProfile(mtPriorityProfile deltasmtp.PriorityProfile) Option {
	return func(s *Server) {
		s.mtPriorityProfile = mtPriorityProfile
	}
}
