// Package deltasmtp contains the types shared by the client and server packages,
// e.g. Status, the command options and the replies.
package deltasmtp

import "time"

// BodyType describes the type of the body.
type BodyType string

const (
	// Body7Bit is BODY=7BIT (RFC 6152).
	Body7Bit BodyType = "7BIT"
	// Body8BitMIME is BODY=8BITMIME (RFC 6152).
	Body8BitMIME BodyType = "8BITMIME"
	// BodyBinaryMIME is BODY=BINARYMIME (RFC 3030).
	BodyBinaryMIME BodyType = "BINARYMIME"
)

// DSNReturn is the value of the DSN RET parameter (RFC 3461).
type DSNReturn string

const (
	// DSNReturnFull requests the full message in a DSN.
	DSNReturnFull DSNReturn = "FULL"
	// DSNReturnHeaders requests only the message headers in a DSN.
	DSNReturnHeaders DSNReturn = "HDRS"
)

// MailOptions contains parameters for the MAIL command, received by the server
// and sent by the client.
type MailOptions struct {
	// Value of BODY= argument, 7BIT, 8BITMIME or BINARYMIME. If it is empty, the
	// client sends BODY=8BITMIME if the server supports it. The client refuses
	// BINARYMIME, it can't send binary content.
	Body BodyType

	// Size of the body. Can be 0 if not specified by client.
	Size int64

	// TLS is required for the message transmission.
	//
	// The message should be rejected if it can't be transmitted
	// with TLS. The client only sends it on a TLS connection (RFC 8689).
	RequireTLS bool

	// SMTPUTF8 is the SMTPUTF8 parameter (RFC 6531): the message envelope or
	// message header contains UTF-8-encoded strings. The client refuses it if
	// the server doesn't support it.
	SMTPUTF8 bool

	// Value of RET= argument, FULL or HDRS.
	Return DSNReturn

	// Envelope identifier set by the client.
	EnvelopeID string

	// Value of the XOORG= argument (Exchange Online), the accepted domain of
	// the sending organization, or nil if unset.
	XOORG *string

	// The authorization identity asserted by the message sender in decoded
	// form with angle brackets stripped.
	//
	// nil value indicates missing AUTH, non-nil empty string indicates
	// AUTH=<>. The server passes AUTH=<> for an unauthenticated client
	// (RFC 4954 section 5).
	//
	// Defined in RFC 4954.
	Auth *string

	// Value of BY= argument or nil if unset.
	DeliverBy *DeliverByOptions

	// Value of MT-PRIORITY= or nil if unset.
	MTPriority *int
}

// VrfyOptions contains parameters for the VRFY command, received by the server
// and sent by the client.
type VrfyOptions struct {
	// SMTPUTF8 is the SMTPUTF8 parameter (RFC 6531): the address and the reply
	// may contain UTF-8 strings. The client refuses it if the server doesn't
	// support it.
	SMTPUTF8 bool
}

// DSNNotify is a value of the DSN NOTIFY parameter (RFC 3461).
type DSNNotify string

const (
	// DSNNotifyNever requests no DSN, it can't be combined with other values.
	DSNNotifyNever DSNNotify = "NEVER"
	// DSNNotifyDelayed requests a DSN if the delivery is delayed.
	DSNNotifyDelayed DSNNotify = "DELAY"
	// DSNNotifyFailure requests a DSN if the delivery failed.
	DSNNotifyFailure DSNNotify = "FAILURE"
	// DSNNotifySuccess requests a DSN if the delivery succeeded.
	DSNNotifySuccess DSNNotify = "SUCCESS"
)

// DSNAddressType is the address type of the DSN ORCPT parameter (RFC 3461, RFC 6533).
type DSNAddressType string

const (
	// DSNAddressTypeRFC822 is an ASCII address.
	DSNAddressTypeRFC822 DSNAddressType = "RFC822"
	// DSNAddressTypeUTF8 is an address that may contain UTF-8 (RFC 6533).
	DSNAddressTypeUTF8 DSNAddressType = "UTF-8"
)

// DeliverByMode is the by-mode of the DELIVERBY BY parameter (RFC 2852).
type DeliverByMode string

const (
	// DeliverByNotify (N) asks for a DSN if the message isn't delivered in time.
	DeliverByNotify DeliverByMode = "N"
	// DeliverByReturn (R) asks to return the message if it isn't delivered in time.
	DeliverByReturn DeliverByMode = "R"
)

// DeliverByOptions is the value of the DELIVERBY BY parameter (RFC 2852).
type DeliverByOptions struct {
	// Seconds until the message has to be delivered. With DeliverByReturn
	// from 1 to 999999999, with DeliverByNotify from -999999999 to 999999999.
	Seconds int
	Mode    DeliverByMode
	// Trace requests a DSN for every relay (the T suffix).
	Trace bool
}

// PriorityProfile is the priority profile advertised with MT-PRIORITY (RFC 6710).
type PriorityProfile string

const (
	// PriorityUnspecified advertises no profile.
	PriorityUnspecified PriorityProfile = ""
	// PriorityMIXER is the MIXER profile.
	PriorityMIXER PriorityProfile = "MIXER"
	// PrioritySTANAG4406 is the STANAG4406 profile.
	PrioritySTANAG4406 PriorityProfile = "STANAG4406"
	// PriorityNSEP is the NSEP profile.
	PriorityNSEP PriorityProfile = "NSEP"
)

// RcptOptions contains parameters for the RCPT command.
type RcptOptions struct {
	// Value of NOTIFY= argument, NEVER or a combination of either of
	// DELAY, FAILURE, SUCCESS.
	Notify []DSNNotify

	// Value of the ORCPT= argument, the original recipient and its type, or
	// empty if unset.
	OriginalRecipientType DSNAddressType
	OriginalRecipient     string

	// Time value of the RRVS= argument
	// or the zero time if unset.
	RequireRecipientValidSince time.Time
}
