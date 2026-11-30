package deltasmtp

import "errors"

var (
	// ErrTooLongLine occurs if the smtp line is too long.
	ErrTooLongLine = errors.New("smtp: too long a line in input stream")

	// ErrBDATReset is returned by the reader passed to Session.Data if the
	// client sends RSET instead of another BDAT command.
	ErrBDATReset = errors.New("smtp: BDAT transfer reset by client")
	// ErrBDATQuit is returned by the reader passed to Session.Data if the
	// client sends QUIT instead of another BDAT command.
	ErrBDATQuit = errors.New("smtp: BDAT transfer ended by client QUIT")
)

// newStatusError returns a rejection with a single line.
func newStatusError(code int, enhCode EnhancedCode, line string) *StatusError {
	return (*StatusError)(NewStatus(code, enhCode, line))
}

// Rejections, shared by all connections. They must not be modified.
var (
	// Connection errors.

	// ErrConnection is returned if a connection error occurs.
	ErrConnection = newStatusError(421, EnhancedCode{4, 4, 0}, "Connection error, sorry")
	// ErrInternal is returned if the server recovered from an internal error (panic).
	ErrInternal = newStatusError(421, EnhancedCode{4, 0, 0}, "Internal server error")
	// ErrTooManyConnections is returned if the server's concurrent connection limit is exceeded.
	ErrTooManyConnections = newStatusError(421, EnhancedCode{4, 3, 2}, "Too many concurrent connections, try again later")
	// ErrTooManyTransactions is returned if the client exceeded the
	// transactions per session (RFC 9422 MAILMAX). The connection is closed.
	ErrTooManyTransactions = newStatusError(421, EnhancedCode{4, 7, 0}, "Too many transactions in this session")
	// ErrTooManyErrors is returned if the client exceeded the rejected commands
	// per session (e.g. guessing passwords or recipients). The connection is closed.
	ErrTooManyErrors = newStatusError(421, EnhancedCode{4, 7, 0}, "Too many errors in this session")
	// ErrIdleTimeout is returned if the client exceeded the read timeout.
	ErrIdleTimeout = newStatusError(421, EnhancedCode{4, 4, 2}, "Idle timeout, bye bye")
	// ErrCommandLineTooLong is returned if a command line exceeds the maximum line length.
	ErrCommandLineTooLong = newStatusError(500, EnhancedCode{5, 4, 0}, "Too long line")

	// Command and sequence errors.

	// ErrBadSyntax is returned if a command line can't be parsed.
	ErrBadSyntax = newStatusError(500, EnhancedCode{5, 5, 2}, "Error: bad syntax")
	// ErrNoParameters is returned if RSET, QUIT or STARTTLS is sent with
	// parameters, none are allowed (RFC 5321 section 4.1.1, RFC 3207 section 4).
	ErrNoParameters = newStatusError(501, EnhancedCode{5, 5, 4}, "Syntax error, no parameters allowed")
	// ErrPathTooLong is returned if an address exceeds the limits of RFC 5321
	// section 4.5.3.1: 64 octets for the local-part, 256 for the path. The reply
	// is the one of section 4.5.3.1.10.
	ErrPathTooLong = newStatusError(501, EnhancedCode{5, 5, 4}, "Path too long")
	// ErrBadSequence is returned if a command is invalid at this point.
	ErrBadSequence = newStatusError(503, EnhancedCode{5, 5, 1}, "Bad sequence of commands")
	// ErrHeloArgRequired is returned if HELO or EHLO is sent without an argument.
	ErrHeloArgRequired = newStatusError(501, EnhancedCode{5, 5, 2}, "Domain/address argument required for HELO")
	// ErrSecureConnectionRequired is returned if a secure connection is enforced and the client didn't use TLS.
	ErrSecureConnectionRequired = newStatusError(530, EnhancedCode{5, 7, 0}, "Must issue a STARTTLS command first")
	// ErrNoAuthMechanism is returned if authentication is enforced but the session offers no mechanism.
	ErrNoAuthMechanism = newStatusError(451, EnhancedCode{4, 0, 0},
		"No auth mechanism available but authentication enforced")

	// MAIL errors.

	// ErrMailSyntax is returned if the MAIL command can't be parsed.
	ErrMailSyntax = newStatusError(501, EnhancedCode{5, 5, 2}, "Was expecting MAIL arg syntax of FROM:<address>")
	// ErrMailParams is returned if the MAIL ESMTP parameters can't be parsed.
	ErrMailParams = newStatusError(501, EnhancedCode{5, 5, 4}, "Unable to parse MAIL ESMTP parameters")
	// ErrUnknownMailArg is returned if MAIL contains an unknown parameter.
	ErrUnknownMailArg = newStatusError(555, EnhancedCode{5, 5, 4}, "Unknown MAIL FROM argument")
	// ErrNonASCIISender is returned if the MAIL address contains non-ASCII
	// characters but SMTPUTF8 was not requested (RFC 6531 section 3.5).
	ErrNonASCIISender = newStatusError(550, EnhancedCode{5, 6, 7}, "Non-ASCII addresses not permitted for that sender")
	// ErrSenderNotAccepted is returned if the address validator rejected the
	// MAIL address (RFC 5321 section 4.2.2).
	ErrSenderNotAccepted = newStatusError(553, EnhancedCode{5, 1, 7}, "Sender address not accepted")
	// ErrMailNotAccepted is returned if the backend rejected MAIL with a non-SMTP error.
	ErrMailNotAccepted = newStatusError(451, EnhancedCode{4, 0, 0}, "Mail not accepted")
	// ErrMalformedSize is returned if the SIZE parameter isn't a valid integer.
	ErrMalformedSize = newStatusError(501, EnhancedCode{5, 5, 4}, "Unable to parse SIZE as an integer")
	// ErrMalformedXOORG is returned if the XOORG parameter is malformed.
	ErrMalformedXOORG = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed XOORG parameter value")
	// ErrXOORGNotImplemented is returned if XOORG is used but not enabled.
	ErrXOORGNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "XOORG is not implemented")
	// ErrSMTPUTF8NotImplemented is returned if SMTPUTF8 is used but not enabled.
	ErrSMTPUTF8NotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "SMTPUTF8 is not implemented")
	// ErrMalformedSMTPUTF8 is returned if the SMTPUTF8 parameter of MAIL or VRFY
	// has a value, it takes none (RFC 6531 section 3.4).
	ErrMalformedSMTPUTF8 = newStatusError(501, EnhancedCode{5, 5, 4}, "SMTPUTF8 takes no value")
	// ErrMalformedREQUIRETLS is returned if the REQUIRETLS parameter has a
	// value, it takes none (RFC 8689 section 3).
	ErrMalformedREQUIRETLS = newStatusError(501, EnhancedCode{5, 5, 4}, "REQUIRETLS takes no value")
	// ErrREQUIRETLSNotImplemented is returned if REQUIRETLS is used but not enabled.
	ErrREQUIRETLSNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "REQUIRETLS is not implemented")
	// ErrBINARYMIMENotImplemented is returned if BODY=BINARYMIME is used but not enabled.
	ErrBINARYMIMENotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "BINARYMIME is not implemented")
	// ErrUnknownBody is returned if the BODY parameter has an unknown value.
	ErrUnknownBody = newStatusError(501, EnhancedCode{5, 5, 4}, "Unknown BODY value")
	// ErrRETNotImplemented is returned if RET is used but DSN isn't enabled.
	ErrRETNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "RET is not implemented")
	// ErrUnknownRET is returned if the RET parameter has an unknown value.
	ErrUnknownRET = newStatusError(501, EnhancedCode{5, 5, 4}, "Unknown RET value")
	// ErrENVIDNotImplemented is returned if ENVID is used but DSN isn't enabled.
	ErrENVIDNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "ENVID is not implemented")
	// ErrMalformedENVID is returned if the ENVID parameter is malformed.
	ErrMalformedENVID = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed ENVID parameter value")
	// ErrMalformedAUTH is returned if the MAIL AUTH parameter is malformed.
	ErrMalformedAUTH = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed AUTH parameter value")
	// ErrMalformedAUTHMailbox is returned if the MAIL AUTH parameter contains an invalid mailbox.
	ErrMalformedAUTHMailbox = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed AUTH parameter mailbox")
	// ErrDELIVERBYNotImplemented is returned if BY is used but DELIVERBY isn't enabled.
	ErrDELIVERBYNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "DELIVERBY is not implemented")
	// ErrMalformedBY is returned if the BY parameter is malformed.
	ErrMalformedBY = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed BY parameter value")
	// ErrBYBelowMinimum is returned if the BY parameter is below the configured minimum.
	ErrBYBelowMinimum = newStatusError(501, EnhancedCode{5, 5, 4}, "BY parameter is below server minimum")
	// ErrMTPRIORITYNotImplemented is returned if MT-PRIORITY is used but not enabled.
	ErrMTPRIORITYNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "MT-PRIORITY is not implemented")
	// ErrMalformedMTPRIORITY is returned if the MT-PRIORITY parameter is malformed.
	ErrMalformedMTPRIORITY = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed MT-PRIORITY parameter value")
	// ErrMTPRIORITYOutOfRange is returned if the MT-PRIORITY parameter is outside the valid range.
	ErrMTPRIORITYOutOfRange = newStatusError(501, EnhancedCode{5, 5, 4}, "MT-PRIORITY is outside valid range")

	// RCPT errors.

	// ErrRcptSyntax is returned if the RCPT command can't be parsed.
	ErrRcptSyntax = newStatusError(501, EnhancedCode{5, 5, 2}, "Was expecting RCPT arg syntax of TO:<address>")
	// ErrRcptParams is returned if the RCPT ESMTP parameters can't be parsed.
	ErrRcptParams = newStatusError(501, EnhancedCode{5, 5, 4}, "Unable to parse RCPT ESMTP parameters")
	// ErrUnknownRcptArg is returned if RCPT contains an unknown parameter.
	ErrUnknownRcptArg = newStatusError(555, EnhancedCode{5, 5, 4}, "Unknown RCPT TO argument")
	// ErrNonASCIIRecipient is returned if a RCPT address contains non-ASCII
	// characters but SMTPUTF8 was not requested (RFC 6531 section 3.5).
	ErrNonASCIIRecipient = newStatusError(553, EnhancedCode{5, 6, 7},
		"Non-ASCII addresses not permitted for that recipient")
	// ErrRcptAddressNotAccepted is returned if the address validator rejected a
	// RCPT address (RFC 5321 section 4.2.2).
	ErrRcptAddressNotAccepted = newStatusError(553, EnhancedCode{5, 1, 3}, "Recipient address not accepted")
	// ErrRcptNotAccepted is returned if the backend rejected RCPT with a non-SMTP error.
	ErrRcptNotAccepted = newStatusError(451, EnhancedCode{4, 0, 0}, "Recipient not accepted")
	// ErrNOTIFYNotImplemented is returned if NOTIFY is used but DSN isn't enabled.
	ErrNOTIFYNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "NOTIFY is not implemented")
	// ErrMalformedNOTIFY is returned if the NOTIFY parameter is malformed.
	ErrMalformedNOTIFY = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed NOTIFY parameter value")
	// ErrORCPTNotImplemented is returned if ORCPT is used but DSN isn't enabled.
	ErrORCPTNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "ORCPT is not implemented")
	// ErrMalformedORCPT is returned if the ORCPT parameter is malformed.
	ErrMalformedORCPT = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed ORCPT parameter value")
	// ErrRRVSNotImplemented is returned if RRVS is used but not enabled.
	ErrRRVSNotImplemented = newStatusError(555, EnhancedCode{5, 5, 4}, "RRVS is not implemented")
	// ErrMalformedRRVS is returned if the RRVS parameter is malformed.
	ErrMalformedRRVS = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed RRVS parameter value")

	// VRFY errors.

	// ErrVrfySyntax is returned if the VRFY command can't be parsed.
	ErrVrfySyntax = newStatusError(501, EnhancedCode{5, 5, 2}, "Was expecting <address>")
	// ErrVrfyParams is returned if the VRFY ESMTP parameters can't be parsed.
	ErrVrfyParams = newStatusError(501, EnhancedCode{5, 5, 4}, "Unable to parse VRFY ESMTP parameters")
	// ErrUnknownVrfyArg is returned if VRFY contains an unknown parameter.
	ErrUnknownVrfyArg = newStatusError(555, EnhancedCode{5, 5, 4}, "Unknown VRFY argument")
	// ErrUTF8ReplyRequired is returned if the reply to VRFY requires UTF-8 but
	// SMTPUTF8 was not requested (RFC 6531 section 3.7.4.2).
	ErrUTF8ReplyRequired = newStatusError(550, EnhancedCode{5, 6, 8},
		"UTF-8 string reply is required, but not permitted by the SMTP client")
	// ErrVrfyAddressNotAccepted is returned if the address validator rejected
	// the VRFY address (RFC 5321 section 4.2.2).
	ErrVrfyAddressNotAccepted = newStatusError(553, EnhancedCode{5, 1, 3}, "Address not accepted")

	// AUTH errors.

	// ErrAuthRequired is returned if authentication is required before the command (RFC 4954).
	ErrAuthRequired = newStatusError(530, EnhancedCode{5, 7, 0}, "Authentication required")
	// ErrAuthFailed is returned if the authentication failed.
	ErrAuthFailed = newStatusError(535, EnhancedCode{5, 7, 8}, "Authentication failed")
	// ErrAuthTemporaryFailure is returned if authentication failed with a non-SMTP error (RFC 4954).
	ErrAuthTemporaryFailure = newStatusError(454, EnhancedCode{4, 7, 0}, "Temporary authentication failure")
	// ErrAuthUnsupported is returned if the authentication is not supported.
	ErrAuthUnsupported = newStatusError(502, EnhancedCode{5, 7, 0}, "Authentication not supported")
	// ErrAuthRequiresEHLO is returned for AUTH after HELO: AUTH is an ESMTP
	// extension (RFC 4954), no mechanism was offered.
	ErrAuthRequiresEHLO = newStatusError(503, EnhancedCode{5, 5, 1}, "Send EHLO first, AUTH requires it")
	// ErrAuthUnknownMechanism is returned if AUTH uses a mechanism that isn't offered (RFC 4954).
	ErrAuthUnknownMechanism = newStatusError(504, EnhancedCode{5, 5, 4}, "Unrecognized authentication type")
	// ErrAlreadyAuthenticated is returned if AUTH is sent after a successful authentication.
	ErrAlreadyAuthenticated = newStatusError(503, EnhancedCode{5, 5, 1}, "Already authenticated")
	// ErrAuthMissingParam is returned if AUTH is sent without a mechanism.
	ErrAuthMissingParam = newStatusError(501, EnhancedCode{5, 5, 4}, "Missing parameter")
	// ErrAuthSyntax is returned if AUTH has more arguments than the mechanism
	// and the initial response (RFC 4954 section 4).
	ErrAuthSyntax = newStatusError(501, EnhancedCode{5, 5, 4}, "Syntax: AUTH mechanism [initial-response]")
	// ErrInvalidBase64 is returned if an AUTH response isn't valid base64.
	ErrInvalidBase64 = newStatusError(501, EnhancedCode{5, 5, 2}, "Invalid base64 data")
	// ErrNoAuthHandler is returned if the session returned no handler for an offered mechanism.
	ErrNoAuthHandler = newStatusError(451, EnhancedCode{4, 0, 0}, "No auth handler for the mechanism")
	// ErrAuthCancelled is returned if the client cancelled the AUTH exchange.
	ErrAuthCancelled = newStatusError(501, EnhancedCode{5, 0, 0}, "Negotiation cancelled")

	// STARTTLS errors.

	// ErrAlreadyTLS is returned if STARTTLS is sent on an encrypted connection.
	ErrAlreadyTLS = newStatusError(502, EnhancedCode{5, 5, 1}, "Already running in TLS")
	// ErrTLSNotSupported is returned if STARTTLS is sent but no TLS config is set.
	ErrTLSNotSupported = newStatusError(502, EnhancedCode{5, 5, 1}, "TLS not supported")
	// ErrTLSConfig is returned if the TLS config couldn't be retrieved.
	ErrTLSConfig = newStatusError(451, EnhancedCode{4, 0, 0}, "TLS config retrieval failed")
	// ErrTLSConfigNil is returned if the TLS config retrieval returned nil.
	ErrTLSConfigNil = newStatusError(451, EnhancedCode{4, 0, 0}, "TLS config retrieval nil returned")

	// DATA and BDAT errors.

	// ErrNoRecipients is returned if DATA or BDAT is sent without an accepted
	// recipient (RFC 5321 section 4.1.1.4).
	ErrNoRecipients = newStatusError(554, EnhancedCode{5, 5, 1}, "No valid recipients")
	// ErrDataTooLarge is returned if the maximum message size is exceeded.
	ErrDataTooLarge = newStatusError(552, EnhancedCode{5, 3, 4}, "Maximum message size exceeded")
	// ErrDataArgs is returned if DATA is sent with arguments.
	ErrDataArgs = newStatusError(501, EnhancedCode{5, 5, 4}, "DATA command should not have any arguments")
	// ErrDataNotRead is returned if Session.Data accepted a DATA message without
	// reading it: without the 354 reply the client didn't send it.
	ErrDataNotRead = newStatusError(451, EnhancedCode{4, 3, 0}, "Message not received, local error")
	// ErrDataBINARYMIME is returned if DATA is used for a BINARYMIME message (RFC 3030 section 3).
	ErrDataBINARYMIME = newStatusError(503, EnhancedCode{5, 5, 1}, "DATA not allowed for BINARYMIME messages")
	// ErrCHUNKINGNotImplemented is returned if BDAT is used but CHUNKING isn't enabled.
	ErrCHUNKINGNotImplemented = newStatusError(502, EnhancedCode{5, 5, 1}, "CHUNKING is not implemented")
	// ErrBDATMissingSize is returned if BDAT is sent without a chunk size.
	ErrBDATMissingSize = newStatusError(501, EnhancedCode{5, 5, 4}, "Missing chunk size argument")
	// ErrBDATTooManyArgs is returned if BDAT is sent with too many arguments.
	ErrBDATTooManyArgs = newStatusError(501, EnhancedCode{5, 5, 4}, "Too many arguments")
	// ErrBDATUnknownArg is returned if BDAT contains an unknown argument.
	ErrBDATUnknownArg = newStatusError(501, EnhancedCode{5, 5, 4}, "Unknown BDAT argument")
	// ErrBDATMalformedSize is returned if the BDAT chunk size is malformed.
	ErrBDATMalformedSize = newStatusError(501, EnhancedCode{5, 5, 4}, "Malformed size argument")
	// ErrBDATExpected is returned if another command is sent during a BDAT transfer,
	// e.g. DATA, which RFC 3030 section 2 requires to be rejected with 503.
	ErrBDATExpected = newStatusError(503, EnhancedCode{5, 5, 1}, "BDAT, RSET or QUIT command expected")
)
