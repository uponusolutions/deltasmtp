package otelsmtp

import (
	"errors"
	"strconv"

	"github.com/uponusolutions/deltasmtp/server"
	"go.opentelemetry.io/otel/attribute"
)

// Attribute keys of deltasmtp, the others are from the OpenTelemetry semantic conventions.
const (
	// CommandKey is the SMTP command, e.g. "RCPT". Commands deltasmtp doesn't
	// know are "_OTHER", a client could send any. It is "" without a command,
	// e.g. a timeout waiting for one or the reply to a panic.
	CommandKey = attribute.Key("smtp.command")
	// ReplyCodeKey is the reply code of a rejection, e.g. 550.
	ReplyCodeKey = attribute.Key("smtp.reply.code")
	// RecipientCountKey is the number of recipients of a message or mail.
	RecipientCountKey = attribute.Key("smtp.recipient.count")
	// AcceptedCountKey is the number of recipients a mail was accepted for.
	AcceptedCountKey = attribute.Key("smtp.recipient.accepted")
	// TemporaryCountKey is the number of recipients that failed temporarily.
	TemporaryCountKey = attribute.Key("smtp.recipient.temporary")
	// PermanentCountKey is the number of recipients that failed permanently.
	PermanentCountKey = attribute.Key("smtp.recipient.permanent")
	// RecipientOutcomeKey is "accepted", "temporary" or "permanent" (failed).
	RecipientOutcomeKey = attribute.Key("smtp.recipient.outcome")
	// MessageSizeKey is the size of a message received or sent, in bytes.
	MessageSizeKey = attribute.Key("smtp.message.size")
	// TLSKey reports whether a connection is encrypted with TLS.
	TLSKey = attribute.Key("smtp.tls")
	// ImplicitTLSKey reports whether a client connects with implicit TLS.
	ImplicitTLSKey = attribute.Key("smtp.tls.implicit")
	// HeloKey is the domain a client greeted with in EHLO or HELO.
	HeloKey = attribute.Key("smtp.helo")
	// AuthenticatedKey reports whether a client succeeded with AUTH.
	AuthenticatedKey = attribute.Key("smtp.authenticated")
	// RefusalReasonKey is why the server refused a connection: "max_connections",
	// "max_connections_per_ip", "closing" or "_OTHER" (an error the server
	// doesn't refuse with).
	RefusalReasonKey = attribute.Key("smtp.refusal.reason")
	// TLSOutcomeKey is how a mailer's connection is secured: "tls", "plain" (as
	// configured), "no_starttls" (SecurityPreferStartTLS, the server doesn't offer
	// STARTTLS) or "starttls_failed" (SecurityPreferStartTLS fell back to plain).
	TLSOutcomeKey = attribute.Key("smtp.tls.outcome")
	// TransferDurationKey is the time a message was transferred in, in seconds:
	// received until its end was read (server), written until the reply to it (client).
	TransferDurationKey = attribute.Key("smtp.transfer.duration")
	// ReplyDurationKey is the time a client waited for the reply after writing a
	// message, in seconds, included in smtp.transfer.duration.
	ReplyDurationKey = attribute.Key("smtp.transfer.reply.duration")
	// TransferRateKey is the size of a message divided by smtp.transfer.duration,
	// in bytes per second.
	TransferRateKey = attribute.Key("smtp.transfer.rate")
)

// RateMinSize is the minimum size of a message recorded in the transfer rate
// metrics: the transfer of a smaller one is dominated by the round trip time,
// not the bandwidth. Spans have the rate of every message.
const RateMinSize = 64 << 10

// rateMinSizeText is RateMinSize for the descriptions of the metrics.
var rateMinSizeText = strconv.Itoa(RateMinSize>>10) + " KiB"

// commands are the commands of the server, another one is "_OTHER".
var commands = [...]string{
	"HELO", "EHLO", "MAIL", "RCPT", "DATA", "BDAT", "RSET", "VRFY",
	"NOOP", "QUIT", "AUTH", "STARTTLS", "EXPN", "HELP", "TURN", "ETRN",
}

// The indexes of the values of smtp.command after those of commands.
const (
	commandNone  = len(commands)     // ""
	commandOther = len(commands) + 1 // "_OTHER"
	commandCount = len(commands) + 2
)

// commandIndex returns the index of cmd in commands, commandNone for "" (no
// command) and commandOther for any other: a client could send any, they
// mustn't become attributes of a metric.
func commandIndex(cmd string) int {
	if cmd == "" {
		return commandNone
	}
	for i, known := range commands {
		if cmd == known {
			return i
		}
	}
	return commandOther
}

// commandName returns the value of smtp.command for the index of commandIndex.
func commandName(i int) string {
	switch i {
	case commandNone:
		return ""
	case commandOther:
		return errorOther
	default:
		return commands[i]
	}
}

// The indexes of the values of smtp.refusal.reason in refusalReasons.
const (
	refusalLimit = iota
	refusalLimitPerIP
	refusalClosing
	refusalOther
)

// refusalReasons are the values of smtp.refusal.reason, by their index.
var refusalReasons = [...]string{
	refusalLimit:      "max_connections",
	refusalLimitPerIP: "max_connections_per_ip",
	refusalClosing:    "closing",
	refusalOther:      errorOther,
}

// refusalIndex returns the index of the reason a connection was refused with err.
func refusalIndex(err error) int {
	switch {
	case errors.Is(err, server.ErrConnectionLimit):
		return refusalLimit
	case errors.Is(err, server.ErrConnectionLimitPerIP):
		return refusalLimitPerIP
	case errors.Is(err, server.ErrServerClosed):
		return refusalClosing
	default:
		return refusalOther
	}
}

// The values of smtp.tls.outcome.
const (
	outcomeTLS            = "tls"
	outcomePlain          = "plain"
	outcomeNoSTARTTLS     = "no_starttls"
	outcomeSTARTTLSFailed = "starttls_failed"
)
