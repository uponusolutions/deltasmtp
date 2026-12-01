package mailer

import (
	"crypto/tls"
	"math"

	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/resolve"
	"github.com/uponusolutions/go-sasl"
)

// DefaultConfig returns the default configuration of a mailer.
func DefaultConfig() Config {
	return Config{
		extra: additionalConfig{
			// Mandatory STARTTLS (RFC 3207) with certificate verification, so
			// mail and credentials are never sent unencrypted by default.
			security: SecurityStartTLS,
			// The minimum a server must accept per transaction (RFC 5321 section
			// 4.5.3.1.8), used if it doesn't advertise RCPTMAX (RFC 9422).
			maxRecipients: 100,
			// Exim's default for smtp_accept_max_per_connection, used if the
			// server doesn't advertise MAILMAX (RFC 9422).
			maxTransactions: 1000,
		},
		client: client.DefaultConfig(),
	}
}

// NewConfig creates a new config with the given options.
func NewConfig(opts ...Option) Config {
	cfg := DefaultConfig()

	for _, o := range opts {
		o(&cfg)
	}

	return cfg
}

// Security describes how the connection is established.
type Security int32

const (
	// SecurityStartTLS always does starttls and fails if the server doesn't
	// support it or the TLS handshake fails. This is the default and the zero
	// value, a Security left unset is the safe choice.
	SecurityStartTLS Security = 0
	// SecurityPreferStartTLS tries to use StartTLS but fallbacks to plain if
	// StartTLS is not available, rejected by the server or the TLS handshake
	// failed. A handshake failure includes the client rejecting the server
	// certificate (e.g. expired or not matching the host name): the mail is
	// then sent over a plain connection instead of returning an error.
	//
	// Security note: this is opportunistic TLS and provides no protection
	// against an active attacker. An attacker on the network path can strip
	// STARTTLS from the EHLO response or break the TLS handshake to force the
	// fallback to a plain connection.
	//
	// If a SASL client is configured, authentication is still performed after
	// such a fallback, i.e. credentials are sent over the unencrypted
	// connection (for mechanisms like PLAIN or LOGIN the password is only
	// base64 encoded). This is intended: the mode prefers delivering over
	// failing. If credentials must never be sent in plain text, use
	// SecurityStartTLS or SecurityTLS instead.
	SecurityPreferStartTLS Security = 1
	// SecurityPlain is always just a plain connection.
	SecurityPlain Security = 2
	// SecurityTLS connects with implicit TLS (RFC 8314).
	SecurityTLS Security = 3
)

// additionalConfig is the configuration of the mailer on top of the client config.
type additionalConfig struct {
	serverAddresses    [][]string  // Format address:port.
	serverAddressIndex int         // first server address to try
	saslClient         sasl.Client // support authentication
	security           Security    // how the connection is secured
	// Per connection, if the server doesn't advertise MAILMAX. An int32 next to
	// security takes its padding, Config and Mailer keep their size classes.
	maxTransactions int32
	tlsConfig       *tls.Config
	maxRecipients   int         // per transaction, if the server doesn't advertise RCPTMAX
	dns             resolve.DNS // MX lookups of Send and Verify, nil is net.DefaultResolver
	// Observes the mails sent, nil for none. A pointer is 8 bytes smaller than
	// the interface, see maxTransactions.
	observer *Observer
}

// Config contains a client config and the mailer config additions.
type Config struct {
	extra  additionalConfig
	client client.Config
}

// Option is an option of the mailer.
type Option func(c *Config)

// WithBasic applies options of the underlying client, e.g. timeouts. Without
// it the client uses client.DefaultConfig.
func WithBasic(opts ...client.Option) Option {
	return func(c *Config) {
		for _, e := range opts {
			e(&c.client)
		}
	}
}

// WithServerAddresses sets the addresses (host:port) of the SMTP server, tried
// in order until a connection succeeds. If all fail, the error is temporary
// unless every address failed permanently. Defaults to none: the package functions
// Send and Verify then deliver to the MX servers of the recipients, a Mailer
// fails with ErrNoServerAddress.
func WithServerAddresses(addrs ...string) Option {
	return func(c *Config) {
		c.extra.serverAddresses = [][]string{addrs}
	}
}

// WithDNS sets the DNS the package functions Send and Verify look up the MX
// servers of the recipients with, if no server addresses are set (e.g. a
// *net.Resolver with its own DNS server, or a wrapper refusing some domains).
// The MX lookups and the address lookup of implicit MX use it, connecting to an
// MX host resolves its name with the system resolver. Defaults to nil, which uses net.DefaultResolver.
func WithDNS(dns resolve.DNS) Option {
	return func(c *Config) {
		c.extra.dns = dns
	}
}

// WithServerAddressesPrio sets the addresses of the SMTP server in priority groups,
// e.g. the MX servers by preference: every group is tried in order, see WithServerAddresses
// (also for the default).
func WithServerAddressesPrio(addrs ...[]string) Option {
	return func(c *Config) {
		c.extra.serverAddresses = addrs
	}
}

// WithServerAddressIndex sets the index of the first server address tried in each
// priority group, the following ones are tried in order, wrapping around. A negative
// index counts from the end, -1 is the last address. Defaults to 0.
func WithServerAddressIndex(index int) Option {
	return func(c *Config) {
		c.extra.serverAddressIndex = index
	}
}

// WithSASLClient sets the SASL client used to authenticate if the server
// supports AUTH. Defaults to nil, no authentication.
//
// With SecurityPreferStartTLS or SecurityPlain the credentials may be sent
// unencrypted, the default SecurityStartTLS and SecurityTLS never do that.
func WithSASLClient(cl sasl.Client) Option {
	return func(c *Config) {
		c.extra.saslClient = cl
	}
}

// WithSecurity sets how the connection is secured.
// Defaults to SecurityStartTLS: STARTTLS is required and the server
// certificate is verified, otherwise connecting fails. Another value than the
// Security constants fails connecting with ErrUnknownSecurity.
func WithSecurity(security Security) Option {
	return func(c *Config) {
		c.extra.security = security
	}
}

// WithTLSConfig sets the TLS config of implicit TLS and STARTTLS. Defaults to nil,
// a zero config verifying the server certificate for the host of the address.
func WithTLSConfig(cfg *tls.Config) Option {
	return func(c *Config) {
		c.extra.tlsConfig = cfg
	}
}

// WithMaxRecipients sets the accepted recipients per transaction if the server doesn't
// advertise RFC 9422 RCPTMAX, see Mailer.SendAdvanced. Defaults to 100, the minimum a
// server must accept (RFC 5321 section 4.5.3.1.8). Zero (or a negative value) disables
// the limit. A rejection for too many recipients lowers it, and RCPTMAX, to the
// accepted ones for the following transactions of the Mailer.
func WithMaxRecipients(maxRecipients int) Option {
	return func(c *Config) {
		c.extra.maxRecipients = maxRecipients
	}
}

// WithMaxTransactions sets the MAIL commands per connection if the server doesn't
// advertise RFC 9422 MAILMAX, the next transaction gets a new connection. Defaults to
// 1000, Exim's default. Zero (or a negative value) disables the limit, a value above
// math.MaxInt32 is math.MaxInt32.
func WithMaxTransactions(maxTransactions int) Option {
	return func(c *Config) {
		c.extra.maxTransactions = int32(min(max(maxTransactions, 0), math.MaxInt32))
	}
}
