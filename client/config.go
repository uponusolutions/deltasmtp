package client

import (
	"context"
	"net"
	"time"
)

// DefaultConfig returns the default configuration of a client.
func DefaultConfig() Config {
	return Config{
		localName: "localhost",
		// As recommended by RFC 5321. For DATA command reply (3xx one) RFC
		// recommends a slightly shorter timeout but we do not bother
		// differentiating these.
		commandTimeout: 5 * time.Minute,
		// 10 minutes + 2 minute buffer in case the server is doing transparent
		// forwarding and also follows recommended timeouts.
		dataTimeout: 12 * time.Minute,
		// 30 seconds, very generous
		tlsHandshakeTimeout: 30 * time.Second,

		// 30 seconds, very generous
		dialTimeout: 30 * time.Second,

		// Reply lines are at most 512 octets (RFC 5321 section 4.5.3.1.5),
		// generous for servers that exceed it.
		maxLineLength: 2000,

		// Max lines of a single (multiline) server response.
		// Real world EHLO responses have less than 50 lines, so this
		// is generous while bounding a response to about 1 MB (with the default max
		// line length of 2000).
		maxResponseLines: 512,

		// The client only reads replies, they are small.
		readerSize: 4096,
		// The message is written through this buffer. DATA writes it line by
		// line, with 32 KiB a 13 MB message needs about 400 instead of 3300
		// writes, about 3 times faster. Larger buffers gain little.
		writerSize: 32 << 10,

		// Use chunking (BDAT) if the server supports it.
		chunking: true,

		// Messages of unknown size are buffered and sent in chunks of 2 MiB.
		chunkingBufferSize: 2 << 20,

		// Pipeline commands (RFC 2920) if the server supports it, saves a
		// round trip per command.
		pipelining: true,
	}
}

// Config contains all configuration needed to configure a smtp client.
type Config struct {
	localName string // the name to use in HELO/EHLO

	// Time to wait for tls handshake to succeed.
	tlsHandshakeTimeout time.Duration

	// Time to wait for dial to succeed.
	dialTimeout time.Duration

	// Opens the connections instead of a net.Dialer, nil for none.
	dialer Dialer

	// Time to wait for command responses (this includes 3xx reply to DATA).
	commandTimeout time.Duration

	// Time for a whole DATA or BDAT transfer, including the reply to the end of the message.
	dataTimeout time.Duration

	// Max length of a reply line, defaults to 2000.
	maxLineLength int

	// Max lines of a single (multiline) response, defaults to 512.
	// A zero or negative value disables the limit.
	maxResponseLines int

	// Size of the read buffer, defaults to 4 KiB.
	readerSize int

	// Size of the write buffer, defaults to 32 KiB.
	writerSize int

	// Size of the buffer used for chunking if the message size is unknown,
	// defaults to 2 MiB. Every full buffer is sent as one chunk.
	// A zero or negative value disables buffering.
	chunkingBufferSize int

	// Observes the connections, nil for none. A pointer keeps Client in its
	// allocation size class, the interface would make it 8 bytes larger.
	observer *Observer

	// Use chunking (BDAT) if the server supports it, defaults to true.
	chunking bool

	// Use pipelining (RFC 2920) if the server supports it, defaults to true.
	pipelining bool
}

// Option defines a client option.
type Option func(c *Config)

// WithDataTimeout sets the timeout for a whole DATA or BDAT transfer.
// It starts when the content can be written and covers all chunks and their replies,
// until the reply to the end of the message.
// Defaults to 12 minutes, zero disables the timeout (no deadline during the transfer).
func WithDataTimeout(dataTimeout time.Duration) Option {
	return func(c *Config) {
		c.dataTimeout = dataTimeout
	}
}

// WithCommandTimeout sets the timeout for every command and its reply, including the greeting.
// The deadline is renewed lazily, so a timeout fires after 100% to 125% of it.
// Defaults to 5 minutes, zero disables the timeout.
func WithCommandTimeout(commandTimeout time.Duration) Option {
	return func(c *Config) {
		c.commandTimeout = commandTimeout
	}
}

// WithDialTimeout sets the dial timeout.
// Defaults to 30 seconds, zero disables the timeout.
func WithDialTimeout(dialTimeout time.Duration) Option {
	return func(c *Config) {
		c.dialTimeout = dialTimeout
	}
}

// Dialer opens a connection to address on the network ("tcp"), like
// (*net.Dialer).DialContext and proxy.ContextDialer of golang.org/x/net/proxy.
type Dialer func(ctx context.Context, network, address string) (net.Conn, error)

// WithDialer sets the function opening the connections instead of a net.Dialer,
// e.g. through a SOCKS5 proxy. It gets the address of the server (an
// internationalized host as A-labels), ServerAddress reports it as well, not the
// proxy. The dial timeout (WithDialTimeout) applies through ctx. DialTLS and
// StartTLS run the TLS handshake on the connection it returns.
//
// It is also the place to refuse addresses, e.g. internal networks for servers users
// configure or MX servers of untrusted recipient domains: a net.Dialer with a Control
// func sees the resolved address actually connected to, the only reliable check:
//
//	client.WithDialer((&net.Dialer{Control: refuseInternal}).DialContext)
//
// Defaults to nil, which dials with a net.Dialer.
func WithDialer(dialer Dialer) Option {
	return func(c *Config) {
		c.dialer = dialer
	}
}

// WithTLSHandshakeTimeout sets the TLS handshake timeout of DialTLS and StartTLS.
// Defaults to 30 seconds, zero disables the timeout.
func WithTLSHandshakeTimeout(tlsHandshakeTimeout time.Duration) Option {
	return func(c *Config) {
		c.tlsHandshakeTimeout = tlsHandshakeTimeout
	}
}

// WithLocalName sets the name sent with EHLO and HELO (a domain or an address
// literal, RFC 5321 section 4.1.1.1), it must not be empty or contain CR or LF:
// Hello fails then. An internationalized domain is sent as A-labels, an invalid
// one fails Hello (ErrRefused). Defaults to "localhost".
func WithLocalName(localName string) Option {
	return func(c *Config) {
		c.localName = localName
	}
}

// WithMaxLineLength sets the maximum length of a reply line, a longer reply closes
// the connection. Defaults to 2000, zero (or a negative value) disables the limit.
func WithMaxLineLength(maxLineLength int) Option {
	return func(c *Config) {
		c.maxLineLength = maxLineLength
	}
}

// WithMaxResponseLines sets the maximum number of lines of a single (multiline)
// server response. Defaults to 512.
// A zero or negative value disables the limit.
func WithMaxResponseLines(maxResponseLines int) Option {
	return func(c *Config) {
		c.maxResponseLines = maxResponseLines
	}
}

// WithEnableCHUNKING sets if chunking (BDAT, RFC 3030) is used when the server
// supports it. It is enabled by default. If disabled, DATA is used.
//
// A message of known size is always sent as a single chunk.
func WithEnableCHUNKING(enabled bool) Option {
	return func(c *Config) {
		c.chunking = enabled
	}
}

// WithChunkingBufferSize sets the size of the buffer used for chunking if
// the message size is unknown. Every full buffer is sent as one chunk, so it
// is the chunk size of such messages. Defaults to 2 MiB.
//
// The buffers are shared by all clients (sync.Pool) and only held while a
// message is written, so a new connection does not allocate its own.
//
// A zero or negative value disables buffering, then every write is sent as
// its own chunk. Only do this if your writes are large enough.
func WithChunkingBufferSize(chunkingBufferSize int) Option {
	return func(c *Config) {
		c.chunkingBufferSize = chunkingBufferSize
	}
}

// WithEnablePIPELINING sets if pipelining (RFC 2920) is used when the server
// supports it. It is enabled by default. If disabled, every command waits for
// its reply before the next one is sent.
func WithEnablePIPELINING(enabled bool) Option {
	return func(c *Config) {
		c.pipelining = enabled
	}
}

// WithReaderSize sets the size of the read buffer, it holds the replies of
// the server. Defaults to 4 KiB, zero or negative uses 4 KiB.
func WithReaderSize(readerSize int) Option {
	return func(c *Config) {
		c.readerSize = readerSize
	}
}

// WithWriterSize sets the size of the write buffer, commands and the message
// are written through it. Defaults to 32 KiB, zero or negative uses 4 KiB.
//
// It is allocated for every connection. A larger buffer means fewer writes
// for a message sent with DATA.
func WithWriterSize(writerSize int) Option {
	return func(c *Config) {
		c.writerSize = writerSize
	}
}
