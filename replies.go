package deltasmtp

// Success and intermediate replies, shared by all connections. They must not be modified.
var (
	// Noop default return.
	Noop = NewStatus(250, EnhancedCode{2, 0, 0}, "I have successfully done nothing")
	// Quit is the reply to QUIT.
	Quit = NewStatus(221, EnhancedCode{2, 0, 0}, "Bye")
	// Reset is the reply to RSET.
	Reset = NewStatus(250, EnhancedCode{2, 0, 0}, "Session reset")
	// VRFY default return.
	VRFY = NewStatus(252, EnhancedCode{2, 5, 0}, "Cannot VRFY user, but will accept message")
	// AuthSucceeded is returned if the authentication succeeded.
	AuthSucceeded = NewStatus(235, EnhancedCode{2, 0, 0}, "Authentication succeeded")
	// StartTLS is returned before the TLS handshake of STARTTLS.
	StartTLS = NewStatus(220, EnhancedCode{2, 0, 0}, "Ready to start TLS")
	// BDATContinue is returned after a BDAT chunk that isn't the last one.
	BDATContinue = NewStatus(250, EnhancedCode{2, 0, 0}, "Continue")
	// Queued is returned if a message was accepted without a queue id.
	Queued = NewStatus(250, EnhancedCode{2, 0, 0}, "OK: queued")
	// StartMailInput is returned if the server is ready to receive the DATA content.
	StartMailInput = NewStatus(354, NoEnhancedCode, "Go ahead. End your data with <CR><LF>.<CR><LF>")
)
