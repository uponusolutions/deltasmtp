package client

import (
	"errors"

	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

var (
	// ErrNotConnected means there is no connection, e.g. it was closed after an error
	// that left it out of sync with the server.
	ErrNotConnected = errors.New("smtp: not connected")
	// ErrPipeliningNotEnabled means pipelining is not active, see Client.PipeliningActive.
	ErrPipeliningNotEnabled = errors.New("smtp: pipelining isn't enabled")
	// ErrPipeliningGroupConcluded means the pending replies have to be read before the next command.
	ErrPipeliningGroupConcluded = errors.New("smtp: pipelining group concluded, read the pending responses")
	// ErrPipeliningNothingPending means a reply was requested (e.g. MailResponse)
	// while no command is pending.
	ErrPipeliningNothingPending = errors.New("smtp: pipelining has no pending responses")
	// ErrPipeliningNoPendingRequired means the command can't be pipelined, the pending
	// replies have to be read first.
	ErrPipeliningNoPendingRequired = errors.New("smtp: command can't be pipelined, read the pending responses")
	// ErrPipeliningCongestion means the command group filled the write buffer and was
	// concluded, the command wasn't sent. Read the pending replies and send it again.
	ErrPipeliningCongestion = errors.New(
		"smtp: pipelining group concluded because of congestion, read the pending responses")
	// ErrRefused means the client refused to send a command, e.g. for an invalid argument
	// or an extension the server doesn't support. Nothing was sent, the connection is unchanged.
	// Check with errors.Is, the error text names the reason.
	ErrRefused = errors.New("smtp: command refused by the client")
	// ErrContentPending is returned by Content and Data instead of a writer if pipelining
	// is active: the writer is returned by ContentResponse or DataResponse once the
	// pending responses are read. It isn't a failure, the transaction goes on.
	ErrContentPending = errors.New("smtp: content pending, the writer follows the pending responses")
	// ErrDataDiscarded is returned by ClearResponses if the server replied 354
	// to a pending DATA: it waits for the message, which isn't sent, so the
	// connection is closed.
	ErrDataDiscarded = errors.New("smtp: DATA accepted while clearing the responses, the connection is closed")
	// ErrContentClosed means the content was written or closed after it was closed.
	ErrContentClosed = smtpwriter.ErrClosed
	// ErrContentSize means a BDAT message with a known size (Bdat, or Content
	// choosing BDAT, with size > 0) got more or fewer bytes than announced.
	// The single chunk is left incomplete and the connection is closed, so the
	// server doesn't accept a cut off message. DATA ignores the size.
	ErrContentSize = smtpwriter.ErrSize
)

// refusedError is a refusal of the client, it matches ErrRefused.
type refusedError string

func (e refusedError) Error() string { return string(e) }

func (refusedError) Is(target error) bool { return target == ErrRefused }

// Permanent marks a refusal as permanent: sending the same command again is
// refused again, see deltasmtp.Failure.Permanent.
func (refusedError) Permanent() bool { return true }
